// cu_handlers.go — computer-use 会话端点(2026-11-13 原生设计 §8)。
// startSession 通用路径(与 exec/shell 同门禁与数据腿路由);请求体仅
// 可选 budget(树预算建议值)与 globalInput(真实输入会话侧门禁的一半,
// 节点侧还须 XNC_CU_GLOBAL_INPUT=1)。
package api

import (
	"encoding/json"
	"net/http"

	"xnc/proto"
)

const cuBodyMaxBytes = 4 << 10 // 请求体仅两个标量字段,4KB 充裕

// cuStart 处理 POST /api/nodes/{id}/computer-use:RBAC operator+(startSession
// 统一路径)→ Create → relay sdata 双腿(非 desktop kind 自动路由)→ 202
// {sessionId, token, websocketUrl}。
func (h *handlers) cuStart(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, cuBodyMaxBytes)
	var req struct {
		Budget      int  `json:"budget"`
		GlobalInput bool `json:"globalInput"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		respondError(w, proto.Err(400, proto.CodeInternal, "bad request"))
		return
	}
	if req.Budget < 0 || req.Budget > 20000 {
		respondError(w, proto.Err(400, proto.CodeInternal, "budget out of range (0..20000)"))
		return
	}
	params, err := json.Marshal(proto.ComputerUseParams{
		Budget: req.Budget, GlobalInput: req.GlobalInput,
	})
	if err != nil {
		respondError(w, proto.Err(500, proto.CodeInternal, "encode params"))
		return
	}
	// globalInput=true = 请求危险能力(真实输入的会话侧半门禁),审计行
	// 须可辨(对齐 exec system=true 标记惯例;另一半门禁在节点机器环境)。')
	var audit map[string]string
	if req.GlobalInput {
		audit = map[string]string{"globalInput": "true"}
	}
	h.startSession(w, r, proto.KindComputerUse, params, "cu.start", "cu.finish", nil, audit, nil, nil)
}
