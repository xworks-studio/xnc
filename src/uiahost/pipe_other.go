//go:build !windows

// pipe_other.go — 非 Windows 桩(CI go-linux 编译门禁:xnc-uia 是
// Windows 会话引擎,其他平台不可服务,listen 恒错误)。
package main

import (
	"errors"
	"net"
)

func listenPipe(pipeName string) (net.Listener, error) {
	return nil, errors.New("uiahost: windows-only (computer-use engine)")
}
