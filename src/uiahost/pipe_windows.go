//go:build windows

// pipe_windows.go — winio named pipe 服务端监听。连接方 = agent(以
// 用户令牌跑,或 SYSTEM 代理);DACL 沿用 xnc-shell 的 SY+BA+own 用户
// SID 模式(镜像 rt pipe 的 BuildUserSddl);secret 仍需 M0 握手证明,
// DACL 只控连接面。
package main

import (
	"fmt"
	"net"
	"strings"

	"github.com/Microsoft/go-winio"
	"golang.org/x/sys/windows"
)

// buildPipeSDDL SY+BA+本进程用户 SID(core 以用户令牌 spawn xnc-uia 时
// 本进程用户即控制台用户,agent 同用户直连;重复 ACE 无害)。
func buildPipeSDDL() string {
	var tok windows.Token
	if err := windows.OpenProcessToken(windows.CurrentProcess(), windows.TOKEN_QUERY, &tok); err != nil {
		return "D:P(A;;GA;;;SY)(A;;GA;;;BA)"
	}
	defer tok.Close()
	u, err := tok.GetTokenUser()
	if err != nil {
		return "D:P(A;;GA;;;SY)(A;;GA;;;BA)"
	}
	return "D:P(A;;GA;;;SY)(A;;GA;;;BA)(A;;GA;;;" + strings.ToUpper(u.User.Sid.String()) + ")"
}

func listenPipe(pipeName string) (net.Listener, error) {
	ln, err := winio.ListenPipe(pipeName, &winio.PipeConfig{
		SecurityDescriptor: buildPipeSDDL(),
		InputBufferSize:    256 * 1024,
		OutputBufferSize:   256 * 1024,
	})
	if err != nil {
		return nil, fmt.Errorf("winio listen: %w", err)
	}
	return ln, nil
}
