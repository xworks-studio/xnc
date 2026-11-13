//go:build !windows

// cu_other.go — CU 处理器的非 Windows 桩:恒回 CU_ERROR
// CU_UNSUPPORTED(Linux 桌面/AT-SPI 未立项,设计 §7;对齐 screen 的
// 防御面模式——kind 已注册,防御旧客户端)。
package session

import (
	"context"
	"encoding/json"

	"github.com/coder/websocket"

	"xnc/proto"
)

// Handle 非 Windows:回 CU_UNSUPPORTED 后返回。
func (h *CU) Handle(_ context.Context, ws *websocket.Conn, _ string, _ json.RawMessage) {
	h.writeError(ws, proto.CuCodeUnsupported, "computer-use requires a Windows interactive session (AT-SPI not yet available)")
}
