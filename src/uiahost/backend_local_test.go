//go:build windows

// backend_local_test.go — 开发机桌面上的本地 UIA 后端冒烟（非 CI：
// 需要交互桌面会话）。全树快照走生产同路径，panic 可见——XIAOXIN 上
// 引擎静默死亡（无 Go panic 输出）的本地复现工具。
package main

import (
	"os"
	"encoding/json"
	"testing"

	"xnc/proto"
)

func TestBackendLocalDesktopSnapshot(t *testing.T) {
	// opt-in:真桌面探针(枚举窗口/弹 WinForms 对话框)——CI 的 Windows
	// runner 是交互会话,COM 能初始化、跳过条件不会触发,必须显式
	// XNC_UIA_LOCAL=1 才跑(2026-11-13 审查:防环境耦合 flake)。
	if os.Getenv("XNC_UIA_LOCAL") != "1" {
		t.Skip("local desktop probe: set XNC_UIA_LOCAL=1 to run")
	}
	b, err := newBackend()
	if err != nil {
		t.Skipf("backend init failed (headless?): %v", err)
	}
	apps, err := b.apps(0)
	if err != nil {
		t.Fatalf("apps: %v", err)
	}
	t.Logf("apps: %d", len(apps))
	if len(apps) == 0 {
		t.Fatal("no top-level windows on this desktop")
	}
	total := 0
	for i, app := range apps {
		root, trunc, werr := b.walk(app, &[]int{400}[0], func(h any, rid string, rect [4]int, hwnd uint64) string {
			return "e"
		})
		if werr != nil {
			t.Errorf("app %d walk: %v", i, werr)
			continue
		}
		n := countTree(root)
		total += n
		if i < 3 {
			b, _ := json.Marshal(&proto.CuTree{Seq: 1, Apps: []proto.CuApp{app}})
			t.Logf("app[%d] pid=%d title=%.30s nodes=%d truncated=%v sample=%.60s", i, app.Pid, app.Title, n, trunc, string(b))
		}
	}
	t.Logf("TOTAL nodes: %d", total)
	if total == 0 {
		t.Fatal("walk produced zero nodes")
	}
}

func countTree(n *proto.CuElement) int {
	if n == nil {
		return 0
	}
	c := 1
	for _, ch := range n.Children {
		c += countTree(ch)
	}
	return c
}
