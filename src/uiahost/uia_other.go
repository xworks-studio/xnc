//go:build !windows

// uia_other.go — 非 Windows 后端桩:初始化恒错(引擎对一切请求回
// CU_ENGINE_OFFLINE)。真正的平台拒绝在 agent 会话层(Linux 不注册
// 本 kind 的 Windows 引擎,回 CU_UNSUPPORTED);本桩兜底防误部署。
package main

import "errors"

func newBackend() (backend, error) {
	return nil, errors.New("uiahost: UIA backend is windows-only")
}

func globalInputEnvEnabled() bool { return false }

// setPerMonitorDpiAwareness 非 Windows 桩(main 的调用点跨平台)。
func setPerMonitorDpiAwareness() {}
