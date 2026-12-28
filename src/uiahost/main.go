// uiahost — xnc-uia.exe:computer-use 会话的节点侧 UIA 引擎
// (2026-11-13 原生设计,docs/superpowers/specs/2026-11-13-native-
// computer-use-design.md §6/§7)。
//
// xnc-core 经 START_TOOL(0x0130)以用户令牌在活动控制台会话内 spawn
// 本进程(与 xnc-shell 同款 spawn 桥语义:secret 行经 stdin 下发,argv
// 零敏感字段);本进程随后:
//
//	1. 在 --pipe 指定的命名管道上监听(DACL SY+BA+own SID,镜像
//	   xnc-shell);
//	2. 与 agent 完成 XNIP 双向 HMAC 握手(proto/ipc,M0 语义);
//	3. 帧循环:0x0132 CU_REQUEST(payload = proto.CuFrame JSON)→
//	   引擎处理(UIA 快照/操作)→ 0x0133 CU_RESPONSE 同 requestId 回帧。
//
// 设计约束(spec 不变式):
//   - 非侵入默认:输入阶梯 UIA Pattern → 窗口消息 → 真实 SendInput
//     (双门禁:会话 params.GlobalInput ∧ 机器环境 XNC_CU_GLOBAL_INPUT=1);
//   - 元素失效纪律:每个 CU_ACT 前重读 RuntimeId+几何比对,漂移即
//     CU_STALE_REF;
//   - 密码红线:IsPassword 元素拒绝输入/设值,快照 value 恒 <redacted>;
//   - 无凭据、无网络、无 UI;仅系统组件依赖(UIAutomationCore)。
//
// COM 线程模型:run() 顶部 LockOSThread 覆盖 COM 初始化与全部服务
// 调用(STA:初始化线程 = 调用线程;netpoller 停泊会迁移 goroutine,
// 锁必须早于 CoInitializeEx——2026-11-13 审查修正)。
package main

import (
	"bufio"
	"runtime"
	"encoding/hex"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"sync"
)

// uiaVersion 必须是 var(非 const):构建期经 ldflags 注入
// `-X main.uiaVersion=<版本>`(installer/build.ps1 六进制版本同源注入)。
// 缺省 0.0.0-dev 标识未走安装器构建的开发产物。
var uiaVersion = "0.0.0-dev"

func main() { os.Exit(run()) }

func run() int {
	var (
		pipe      = flag.String("pipe", "", "pipe name to listen on (required)")
		secretIn  = flag.Bool("secret-stdin", false, "read 64-hex pipe secret from stdin")
		logFile   = flag.String("log-file", "", "also append log output to this file (service spawns have no console)")
		showVer   = flag.Bool("version", false, "print uiahost version and exit")
	)
	flag.Parse()

	if *showVer {
		fmt.Println(uiaVersion)
		return 0
	}

	if *logFile != "" {
		// 服务模式(无 console):--log-file 双写 stderr+文件,懒打开 +
		// 8MB×3 轮转(与 xnc-shell 同一单一日志通道规范,2026-09-15)。
		lw := &logFileWriter{path: *logFile}
		defer lw.Close()
		h := slog.NewTextHandler(io.MultiWriter(os.Stderr, lw), nil)
		slog.SetDefault(slog.New(h))
	}

	if *pipe == "" || !*secretIn {
		fmt.Fprintln(os.Stderr, "usage: xnc-uia.exe --pipe <name> --secret-stdin [--log-file PATH]")
		return 1
	}

	// secret 行:恰好 64 hex(32 字节),可选尾部换行——镜像 xnc-shell 的
	// --secret-stdin 语义(core 写入后关写端,EOF 即契约终结)。
	br := bufio.NewReader(os.Stdin)
	secret, err := readSecretStdin(br)
	if err != nil {
		fmt.Fprintf(os.Stderr, "xnc-uia: %v\n", err)
		return 1
	}

	// COM STA 线程亲和:初始化线程必须 = 后续全部 UIA 调用线程。锁从
	// run() 顶部一直持有到进程退出(serveConn 不再自锁;netpoller 停泊
	// 会迁移 goroutine,晚锁 = 盲抽线程——审查 P1)。
	runtime.LockOSThread()
	setPerMonitorDpiAwareness()
	slog.Info("uiahost starting", "version", uiaVersion, "pid", os.Getpid())
	// 引擎后端:Windows = UIA COM;其余平台 = CU_UNSUPPORTED 桩
	// (CI go-linux 编译门禁要求本模块可交叉编译)。
	backend, backendErr := newBackend()
	if backendErr != nil {
		slog.Error("uiahost: backend init failed", "err", backendErr)
	}
	if cb, ok := backend.(interface{ close() }); ok {
		defer cb.close()
	}
	if err := servePipe(*pipe, secret, backend, backendErr); err != nil {
		slog.Error("uiahost: serve ended", "err", err)
		return 1
	}
	return 0
}

// readSecretStdin 恰好 64 hex 字符 + 可选换行(镜像 xnc-shell;stdin 之后
// 无后续帧——CU 引擎的请求全走命名管道,不经 stdin)。
func readSecretStdin(br *bufio.Reader) ([]byte, error) {
	line, err := br.ReadString('\n')
	// 非 EOF 的读错误一律拒绝(对齐 shellhost 语义;只容忍"无换行结尾
	// 但内容完整"的 EOF 形态)。')
	if err != nil && err != io.EOF {
		return nil, fmt.Errorf("secret stdin: %w", err)
	}
	// 去可选 \r\n / \n
	for len(line) > 0 && (line[len(line)-1] == '\n' || line[len(line)-1] == '\r') {
		line = line[:len(line)-1]
	}
	if len(line) != 64 {
		return nil, fmt.Errorf("secret stdin: want 64 hex chars, got %d", len(line))
	}
	secret, err := hex.DecodeString(line)
	if err != nil {
		return nil, fmt.Errorf("secret stdin: %w", err)
	}
	return secret, nil
}

// ---- 日志文件(镜像 xnc-shell 的懒打开 + rename 链轮转) ----

const (
	logRotateMaxBytes int64 = 8 << 20
	logRotateKeep           = 3
)

func rotateLogFile(path string, keep int) bool {
	for i := keep - 1; i >= 1; i-- {
		_ = os.Rename(fmt.Sprintf("%s.%d", path, i), fmt.Sprintf("%s.%d", path, i+1))
	}
	return os.Rename(path, path+".1") == nil
}

type logFileWriter struct {
	path   string
	mu     sync.Mutex
	f      *os.File
	size   int64
	max    int64
	failed bool
}

func (w *logFileWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.f == nil && !w.failed {
		f, err := os.OpenFile(w.path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
		if err != nil {
			w.failed = true
			fmt.Fprintf(os.Stderr, "xnc-uia: --log-file %s: %v (continuing on stderr only)\n", w.path, err)
			return len(p), nil
		}
		w.f = f
		if st, serr := f.Stat(); serr == nil {
			w.size = st.Size()
		}
		if w.max == 0 {
			w.max = logRotateMaxBytes
		}
	}
	if w.f != nil {
		if w.size+int64(len(p)) > w.max {
			_ = w.f.Close()
			rotated := rotateLogFile(w.path, logRotateKeep)
			if f, err := os.OpenFile(w.path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644); err == nil {
				w.f = f
				if rotated {
					w.size = 0
				} else if st, serr := f.Stat(); serr == nil {
					w.size = st.Size()
				}
			} else {
				// 重开失败置 nil 走 stderr 降级,后续写可再尝试打开。
				w.f = nil
				return len(p), nil
			}
		}
		n, err := w.f.Write(p)
		w.size += int64(n)
		return n, err
	}
	return len(p), nil
}

func (w *logFileWriter) Close() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.f == nil {
		return nil
	}
	err := w.f.Close()
	w.f = nil
	return err
}
