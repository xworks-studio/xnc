// server.go — xnc-shell pipe 服务端骨架:单连接 accept → M0 双向 HMAC
// 握手(server 半边,镜像 core/desktoppipe 时序)→ 按 mode 分派。
// 握手失败即断连等下一个连接(secret 不外泄,无重试语义)。
package main

import (
	"fmt"
	"log/slog"
	"net"
	"os"
	"sync"
	"time"

	"xnc/proto/ipc"
)

// serverOpts 汇总 main flag 解析结果(测试注入点)。
type serverOpts struct {
	pipe    string
	secret  []byte
	profile string // 已白名单化的 profile 名
	exe     string // 已解析的 exe 路径
	mode    string // "interactive" | "oneshot"
	cols    int
	rows    int
	cwd     string
	env     []string
	command string
	timeout int // 秒;<=0 = oneshot 默认 300,interactive 不适用
	log     *slog.Logger
}

func (o *serverOpts) logger() *slog.Logger {
	if o.log != nil {
		return o.log
	}
	return slog.Default()
}

// serveConn 对一条已 accept 的连接做握手 + 模式分派。
func serveConn(conn net.Conn, o *serverOpts) error {
	if _, err := ipc.ServerHandshake(conn, o.secret, uint32(os.Getpid())); err != nil {
		_ = conn.Close()
		return fmt.Errorf("shellhost: handshake: %w", err)
	}
	switch o.mode {
	case "interactive":
		return runInteractive(conn, o)
	case "oneshot":
		return runOneshot(conn, o)
	}
	_ = conn.Close()
	return fmt.Errorf("shellhost: unknown mode %q", o.mode)
}

// lockedFrameWriter 串行化 SetWriteDeadline + WriteFrame,避免 stdout/stderr
// 双泵与终态帧并发写损坏帧边界或竞争写超时。
type lockedFrameWriter struct {
	mu   sync.Mutex
	conn net.Conn
}

func (w *lockedFrameWriter) Write(f *ipc.Frame, timeout time.Duration) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if timeout > 0 {
		_ = w.conn.SetWriteDeadline(time.Now().Add(timeout))
	}
	return ipc.WriteFrame(w.conn, f)
}
