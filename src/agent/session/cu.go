// cu.go — computer-use 会话处理器(2026-11-13 原生设计 §7)。
//
// 形态:session.Handler(有会话 WS)。会话 WS text 帧(proto.CuFrame
// JSON)与 xnc-uia 引擎管道帧双向透传——agent 不解析 CU 语义(泵不
// 透明),只做三件事:
//
//	1. 经 xnc-core START_TOOL(0x0130)以用户令牌在活动控制台会话拉起
//	   xnc-uia.exe;
//	2. 直拨其命名管道(XNIP + M0 HMAC 握手,shellpipe 同款);
//	3. 会话参数(Budget/GlobalInput)经 CU_CONFIG 首帧下发引擎——真实
//	   输入双门禁的会话侧一半在引擎内合并判定(spec §11.3)。
//
// 平台分叉:Windows 见 cu_windows.go;其余平台 cu_other.go 恒回
// CU_ERROR CU_UNSUPPORTED(对齐 screen 的防御面模式;Linux 桌面/AT-SPI
// 未立项)。
package session

import (
	"context"
	"encoding/json"
	"log/slog"
	"time"

	"github.com/coder/websocket"

	"xnc/proto"
)

// cuWsWriteTimeout 会话 WS 逐写超时(CU_ERROR 写出与泵转发共用;
// 10s 对齐 exec/shell——客户端零窗口/半开时防挂死钉住会话与引擎,
// 2026-11-13 审查修正)。
const cuWsWriteTimeout = 10 * time.Second

// CU computer-use 处理器。
type CU struct {
	Log *slog.Logger
	// StateDir 凭据解析用(core secret 缺省路径),与 desktop 同源
	// (env → XNCCore 服务缺省)。Linux 形态不读。
	StateDir string
}

// NewCU 构造(平台行为差异在 dialCU 实现)。
func NewCU(stateDir string, log *slog.Logger) *CU {
	return &CU{Log: log, StateDir: stateDir}
}

// writeError 向会话 WS 写一条 CU_ERROR text 帧并返回(创建即失败路径)。
func (h *CU) writeError(ws *websocket.Conn, code, detail string) {
	f, err := proto.NewCuFrame(proto.CuTypeError, proto.CuError{Code: code, Detail: detail})
	if err != nil {
		return
	}
	b, err := json.Marshal(f)
	if err != nil {
		return
	}
	wctx, cancel := context.WithTimeout(context.Background(), cuWsWriteTimeout)
	defer cancel()
	_ = ws.Write(wctx, websocket.MessageText, b)
}

// parseParams 解析会话 Params(坏形态 → CU_BAD_REQUEST;空 Params 合法,
// 全默认)。
func (h *CU) parseParams(raw json.RawMessage) (proto.ComputerUseParams, bool) {
	var p proto.ComputerUseParams
	if len(raw) == 0 {
		return p, true
	}
	if err := json.Unmarshal(raw, &p); err != nil {
		return proto.ComputerUseParams{}, false
	}
	return p, true
}
