//go:build windows

// conpty_windows.go — Windows ConPTY 封装(移植复制自 agent/session/conpty_windows.go,
// 原文件不动;原注释头说明其 Gate B 真机验证出身)。
// 原型（docs/superpowers/spikes/gateb-conpty/prototype-direct-xsys.go）。
// 两个 Gate B 验证的不变量（违反即子进程 0xC0000142 或静默脱离 pty）：
//  1. UpdateProcThreadAttribute 的 lpValue 必须传 HPCON 句柄【值】（经
//     uintptr 重解释的 unsafe.Pointer），不是 &handle——传 &hpcon 实测得到
//     子进程退出码 0xC0000142；
//  2. 子进程 STARTUPINFO 必须置 STARTF_USESTDHANDLES，否则子进程静默不挂
//     pty（输出丢失但退出码 0）。
package main

import (
	"fmt"
	"io"
	"os"
	"sort"
	"strings"
	"sync"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

type conPTY struct {
	hpc      windows.Handle
	proc     windows.Handle
	thr      windows.Handle
	pid      int
	inW      io.WriteCloser // CLI → pty input（写端）
	outR     io.ReadCloser  // pty output → CLI（读端）
	doneCh   chan struct{}  // 单收割 goroutine 退出信号
	mu       sync.Mutex
	exitCode uint32
	hasExit  bool
	waitErr  error
	closeMu  sync.Mutex
	closed   bool
}

// buildEnvBlock 合并当前进程环境与追加 K=V,编码为 Win32 UTF-16 双 NUL
// 结尾环境块(CREATE_UNICODE_ENVIRONMENT 要求按大小写不敏感键排序)。
func buildEnvBlock(extra []string) (*uint16, error) {
	valid := filterValidEnv(extra)
	if len(valid) == 0 {
		return nil, nil
	}
	merged := make(map[string]string)
	origKey := make(map[string]string)
	put := func(kv string) {
		k, v, ok := strings.Cut(kv, "=")
		if !ok || k == "" {
			return
		}
		lk := strings.ToLower(k)
		origKey[lk] = k
		merged[lk] = v
	}
	for _, kv := range os.Environ() {
		put(kv)
	}
	for _, kv := range valid {
		put(kv)
	}
	keys := make([]string, 0, len(merged))
	for lk := range merged {
		keys = append(keys, lk)
	}
	sort.Strings(keys)
	var u16 []uint16
	for _, lk := range keys {
		entry, err := windows.UTF16FromString(origKey[lk] + "=" + merged[lk])
		if err != nil {
			return nil, err
		}
		u16 = append(u16, entry...)
	}
	u16 = append(u16, 0)
	return &u16[0], nil
}

func startConPTY(cols, rows int, cwd string, env []string, exe string, args ...string) (*conPTY, error) {
	// 管道 1：CLI 写 inW → pty 读 inR。管道 2：pty 写 outW → CLI 读 outR。
	var inR, inWraw, outRraw, outW windows.Handle
	if err := windows.CreatePipe(&inR, &inWraw, nil, 0); err != nil {
		return nil, fmt.Errorf("input pipe: %w", err)
	}
	if err := windows.CreatePipe(&outRraw, &outW, nil, 0); err != nil {
		windows.CloseHandle(inR)
		windows.CloseHandle(inWraw)
		return nil, fmt.Errorf("output pipe: %w", err)
	}

	var hpc windows.Handle
	if err := windows.CreatePseudoConsole(windows.Coord{X: int16(cols), Y: int16(rows)}, inR, outW, 0, &hpc); err != nil {
		windows.CloseHandle(inR)
		windows.CloseHandle(outW)
		windows.CloseHandle(inWraw)
		windows.CloseHandle(outRraw)
		return nil, fmt.Errorf("CreatePseudoConsole: %w", err)
	}
	// pty 侧的管道端点 CreatePseudoConsole 已自行持有，立即关闭本侧副本。
	windows.CloseHandle(inR)
	windows.CloseHandle(outW)

	alist, err := windows.NewProcThreadAttributeList(1)
	if err != nil {
		windows.ClosePseudoConsole(hpc)
		windows.CloseHandle(inWraw)
		windows.CloseHandle(outRraw)
		return nil, fmt.Errorf("attribute list: %w", err)
	}
	defer alist.Delete()
	// 不变量 1：HPCON 是 C 的 void*——lpValue 必须是句柄值本身，不是 &hpc。
	hp := hpc
	hpPtr := *(*unsafe.Pointer)(unsafe.Pointer(&hp))
	if err := alist.Update(windows.PROC_THREAD_ATTRIBUTE_PSEUDOCONSOLE, hpPtr, unsafe.Sizeof(hp)); err != nil {
		windows.ClosePseudoConsole(hpc)
		windows.CloseHandle(inWraw)
		windows.CloseHandle(outRraw)
		return nil, fmt.Errorf("UpdateProcThreadAttribute: %w", err)
	}

	siEx := &windows.StartupInfoEx{ProcThreadAttributeList: alist.List()}
	siEx.StartupInfo.Cb = uint32(unsafe.Sizeof(*siEx))
	// 不变量 2：conpty 库会设置该标志，实测缺它子进程脱离 pty（输出丢失）。
	siEx.StartupInfo.Flags |= windows.STARTF_USESTDHANDLES

	// lpApplicationName=nil 时 CreateProcess 自行解析命令行首 token 并搜
	// PATH；exe 含空格（如 Program Files 下的 pwsh 全路径）须加引号。
	cmdline := quoteWindowsArg(exe)
	for _, a := range args {
		cmdline += " " + a
	}
	cmd16, err := windows.UTF16PtrFromString(cmdline)
	if err != nil {
		windows.ClosePseudoConsole(hpc)
		windows.CloseHandle(inWraw)
		windows.CloseHandle(outRraw)
		return nil, err
	}
	var cwd16 *uint16
	if cwd != "" {
		cwd16, err = windows.UTF16PtrFromString(cwd)
		if err != nil {
			windows.ClosePseudoConsole(hpc)
			windows.CloseHandle(inWraw)
			windows.CloseHandle(outRraw)
			return nil, err
		}
	}
	envBlock, err := buildEnvBlock(env)
	if err != nil {
		windows.ClosePseudoConsole(hpc)
		windows.CloseHandle(inWraw)
		windows.CloseHandle(outRraw)
		return nil, err
	}
	creationFlags := uint32(windows.EXTENDED_STARTUPINFO_PRESENT)
	if envBlock != nil {
		creationFlags |= windows.CREATE_UNICODE_ENVIRONMENT
	}
	// 属性表必须伴随 EXTENDED_STARTUPINFO_PRESENT；伪控制台句柄经属性表
	// 传递，inheritHandles 必须为 false（照原型）。
	var pi windows.ProcessInformation
	err = windows.CreateProcess(nil, cmd16, nil, nil, false,
		creationFlags, envBlock, cwd16, &siEx.StartupInfo, &pi)
	if err != nil {
		windows.ClosePseudoConsole(hpc)
		windows.CloseHandle(inWraw)
		windows.CloseHandle(outRraw)
		return nil, fmt.Errorf("CreateProcess: %w", err)
	}

	p := &conPTY{
		hpc: hpc, proc: pi.Process, thr: pi.Thread, pid: int(pi.ProcessId),
		inW:    os.NewFile(uintptr(inWraw), "pty-in"),
		outR:   os.NewFile(uintptr(outRraw), "pty-out"),
		doneCh: make(chan struct{}),
	}
	// 单收割 goroutine 独占 p.proc/p.thr 句柄生命周期,消除 Wait 与
	// KillAndClose 并发 CloseHandle 造成的 UAF 及 exitCode 数据竞争。
	go p.reap()
	return p, nil
}

func (p *conPTY) reap() {
	defer close(p.doneCh)
	var (
		code    uint32
		hasExit bool
		werr    error
	)
	ev, err := windows.WaitForSingleObject(p.proc, windows.INFINITE)
	if err != nil {
		werr = err
	} else if ev != uint32(windows.WAIT_OBJECT_0) {
		werr = fmt.Errorf("conpty wait event=%d", ev)
	} else if cerr := windows.GetExitCodeProcess(p.proc, &code); cerr != nil {
		werr = cerr
	} else {
		hasExit = true
	}
	p.mu.Lock()
	p.exitCode = code
	p.hasExit = hasExit
	p.waitErr = werr
	p.mu.Unlock()
	windows.CloseHandle(p.proc)
	windows.CloseHandle(p.thr)
}

// quoteWindowsArg 仅对含空白/引号的 exe 补引号（反斜杠不动——原型用 %q 会
// 把路径反斜杠翻倍，靠 Win32 路径归一化侥幸可用；此处不复刻）。
func quoteWindowsArg(s string) string {
	if strings.ContainsAny(s, " \t\"") {
		return `"` + strings.ReplaceAll(s, `"`, ``) + `"`
	}
	return s
}

func (p *conPTY) Resize(cols, rows int) error {
	return windows.ResizePseudoConsole(p.hpc, windows.Coord{X: int16(cols), Y: int16(rows)})
}

// Wait 阻塞至单收割 goroutine 落定退出码。
func (p *conPTY) Wait() error {
	<-p.doneCh
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.waitErr
}

// ExitCode 线程安全读取已落定的退出码。
func (p *conPTY) ExitCode() (uint32, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.exitCode, p.hasExit
}

// KillAndClose 幂等收尾：杀进程树 → 有界等收割 goroutine → 关 pty 与管道。
// proc/thr 句柄由 reap() 独占关闭,绝不在此并发 CloseHandle。
func (p *conPTY) KillAndClose() {
	p.closeMu.Lock()
	defer p.closeMu.Unlock()
	if p.closed {
		return
	}
	p.closed = true

	killTree(p.pid)
	select {
	case <-p.doneCh:
	case <-time.After(5 * time.Second):
	}
	windows.ClosePseudoConsole(p.hpc)
	_ = p.inW.Close()
	_ = p.outR.Close()
}
