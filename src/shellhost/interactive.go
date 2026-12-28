//go:build windows

// interactive.go — --mode interactive:ConPTY 承载交互 shell(移植自
// agent/session/shell.go 的交互循环),SHELL_BEGIN 先于任何输出;
// pty 输出 → SHELL_DATA(stdout);SHELL_DATA(stdin) → pty 输入;
// SHELL_RESIZE 实时生效;SHELL_KILL / 对端断开 / shell 退出 →
// KillAndClose(杀树)+ SHELL_EXIT 终态。
package main

import (
	"net"
	"time"

	"xnc/proto/ipc"
)

const (
	interactiveDefaultCols = 120
	interactiveDefaultRows = 30
	interactiveMaxDim      = 1000
)

// runInteractive 在一条已握手的连接上承载交互 shell 直至终态。
func runInteractive(conn net.Conn, o *serverOpts) error {
	defer conn.Close()
	fw := &lockedFrameWriter{conn: conn}

	cols, rows := o.cols, o.rows
	if cols < 1 || cols > interactiveMaxDim {
		cols = interactiveDefaultCols
	}
	if rows < 1 || rows > interactiveMaxDim {
		rows = interactiveDefaultRows
	}

	// 启动参数:仅 pwsh/powershell 传 -NoLogo 与主机名提示符(避免 cmd/bash 误解析)。
	var args []string
	if o.profile == "PWSH" || o.profile == "POWERSHELL" {
		args = []string{"-NoLogo", "-NoExit", "-Command",
			"function global:prompt { '[' + $env:COMPUTERNAME + '] PS ' + $executionContext.SessionState.Path.CurrentLocation + '> ' }"}
	}
	pty, err := startConPTY(cols, rows, o.cwd, o.env, o.exe, args...)
	if err != nil {
		o.logger().Warn("shellhost conpty start failed", "err", err)
		_ = fw.Write(&ipc.Frame{MessageType: msgShellState, Payload: encodeState(stateSpawnFailed)}, dataWriteTimeout)
		_ = fw.Write(&ipc.Frame{MessageType: msgShellExit, Payload: encodeExit(1)}, dataWriteTimeout)
		return nil
	}
	defer pty.KillAndClose()

	// SHELL_BEGIN 先于任何输出帧。
	if err := fw.Write(&ipc.Frame{
		MessageType: msgShellBegin, Payload: encodeBegin(uint16(cols), uint16(rows), o.profile),
	}, dataWriteTimeout); err != nil {
		return nil
	}

	done := make(chan struct{}) // pty 输出泵退出
	go func() { // pty → SHELL_DATA(stdout)
		defer close(done)
		buf := make([]byte, 32*1024)
		for {
			n, err := pty.outR.Read(buf)
			if n > 0 {
				if we := fw.Write(&ipc.Frame{
					MessageType: msgShellData, Payload: encodeData(streamStdout, buf[:n]),
				}, dataWriteTimeout); we != nil {
					return
				}
			}
			if err != nil {
				return
			}
		}
	}()

	gone := make(chan struct{}) // 读侧(对端断开/kill)
	go func() {
		defer close(gone)
		for {
			f, err := ipc.ReadFrame(conn)
			if err != nil {
				return
			}
			switch f.MessageType {
			case msgShellData:
				stream, data, err := decodeData(f.Payload)
				if err != nil || stream != streamStdin || len(data) == 0 {
					continue
				}
				if _, err := pty.inW.Write(data); err != nil {
					return
				}
			case msgShellResize:
				c, r, err := decodeResize(f.Payload)
				if err == nil && c > 0 && c <= interactiveMaxDim && r > 0 && r <= interactiveMaxDim {
					_ = pty.Resize(int(c), int(r))
				}
			case msgShellKill:
				return // KillAndClose(杀树)由 defer 收尾
			}
		}
	}()

	waitCh := make(chan error, 1)
	go func() { waitCh <- pty.Wait() }()
	killed := false
	select {
	case <-waitCh: // shell 退出(exit 命令):捕获退出码
	case <-done: // 输出流结束(pty 关闭;Wait/KillAndClose 兜底收割)
	case <-gone: // 对端断开 / KILL:杀树语义
		killed = true
	}
	// 先收尾(KillAndClose 幂等,内含 5s 进程退出等待),再等待输出泵落定
	// (有界 2s,避免丢失末尾输出),最后上报终态。
	pty.KillAndClose()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
	}
	exitCode, ok := pty.ExitCode()
	if !ok {
		exitCode = 1 // 未捕获到退出码:视为异常终态
	}
	if killed && exitCode == 0 {
		exitCode = 1
	}
	_ = fw.Write(&ipc.Frame{MessageType: msgShellExit, Payload: encodeExit(exitCode)}, dataWriteTimeout)
	return nil
}
