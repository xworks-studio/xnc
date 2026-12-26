// command.go — oneshot 模式命令行构造(环境变量改经 cmd.Env 注入,杜绝
// shell 字符串拼接注入风险):
//
//	bash       → <exe> -c <command>
//	cmd        → cmd /c <command>
//	pwsh/ps    → <exe> -NoLogo -NonInteractive -ExecutionPolicy Bypass
//	             -Command <command>
package main

import (
	"fmt"
	"os"
	"os/exec"
	"strings"
)

// filterValidEnv 保留格式合法(含 '=' 且键非空)的 K=V 项。
func filterValidEnv(env []string) []string {
	var valid []string
	for _, kv := range env {
		k, _, ok := strings.Cut(kv, "=")
		if !ok || k == "" {
			continue
		}
		valid = append(valid, kv)
	}
	return valid
}

// buildOneshotCommand 按已解析的 profile/exe 构造 oneshot 命令。
func buildOneshotCommand(profile, exe, command string, env []string) (*exec.Cmd, error) {
	var cmd *exec.Cmd
	switch profile {
	case "BASH":
		cmd = exec.Command(exe, "-c", command)
	case "CMD":
		cmd = exec.Command(exe, "/c", command)
	case "PWSH", "POWERSHELL":
		// -ExecutionPolicy Bypass:oneshot 内联 -Command 亦受策略影响的
		// 边缘场景与 agent 行为保持一致(agent 脚本模式携带;此处随行)。
		cmd = exec.Command(exe, "-NoLogo", "-NonInteractive", "-ExecutionPolicy", "Bypass",
			"-Command", command)
	default:
		return nil, fmt.Errorf("unsupported profile %q", profile)
	}
	if valid := filterValidEnv(env); len(valid) > 0 {
		cmd.Env = append(os.Environ(), valid...)
	}
	return cmd, nil
}
