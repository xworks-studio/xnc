//go:build !windows

// handler_other.go — 非 Windows：desktop kind 不注册（NewHandler 恒 nil，
// 引擎走既有 refused 路径）。
package desktop

import (
	"context"
	"encoding/json"
	"log/slog"

	"xnc/agent/display"
)

// Handler 为非 Windows 占位类型，与 Windows 版保持相同方法签名以便编译通过。
type Handler struct{}

func NewHandler(_, _ string, _ *slog.Logger, _ *display.Manager) *Handler { return nil }

func (*Handler) SessionStart(context.Context, string, json.RawMessage) {}

func (*Handler) Close() error { return nil }
