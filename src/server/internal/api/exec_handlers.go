package api

import (
	"encoding/json"
	"net/http"

	"xnc/proto"
)

const (
	execScriptMaxBytes = 256 * 1024
	execTimeoutDefault = 300
	execTimeoutMax     = 86400
	// execBodyMaxBytes：请求体上限 512KB——覆盖 256KB script 加 JSON 结构与
	// 其余字段的转义开销，先于解码生效，杜绝无限缓冲。
	execBodyMaxBytes = 512 * 1024
)

// execReq 的 TimeoutSec 为指针：缺省（nil）→ 默认 300；显式给出则必须
// 落在 [1, 86400]——显式 0 视为非法（客户端想用默认值应省略字段）。
type execReq struct {
	Command    string   `json:"command"`
	Script     string   `json:"script"`
	TimeoutSec *int     `json:"timeoutSec"`
	Cwd        string   `json:"cwd"`
	Shell      string   `json:"shell"`
	Env        []string `json:"env"`
	// System(M2-Slice2):SYSTEM 令牌显式请求,owner-only RBAC +
	// 审计 system=true;缺省 false = 用户令牌(spec §8.4 不隐式提权)。
	System bool `json:"system"`
}

// execStart 处理 POST /api/nodes/{id}/exec：鉴权（router 中间件）+ RBAC
// （operator 及以上；system=true 收紧为 owner-only，M2-Slice2）→ 校验 →
// 委托 startSession（session_dispatch.go）。
func (h *handlers) execStart(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, execBodyMaxBytes)

	var req execReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		respondError(w, proto.Err(400, proto.CodeInternal, "bad request"))
		return
	}
	// system 令牌 = owner-only：operator 403 由 requireMinRole 统一写出。
	if req.System && !h.requireSystemRole(w, r) {
		return
	}
	timeout := execTimeoutDefault
	if req.TimeoutSec != nil {
		timeout = *req.TimeoutSec
	}
	switch {
	case req.Command == "" && req.Script == "":
		respondError(w, proto.Err(400, proto.CodeInternal, "command or script required"))
		return
	case req.Command != "" && req.Script != "":
		respondError(w, proto.Err(400, proto.CodeInternal, "command and script are exclusive"))
		return
	case len(req.Script) > execScriptMaxBytes:
		respondError(w, proto.Err(400, proto.CodeFileTooLarge, "script exceeds 256KB"))
		return
	case timeout < 1 || timeout > execTimeoutMax:
		respondError(w, proto.Err(400, proto.CodeInternal, "timeoutSec out of range"))
		return
	}

	params, err := json.Marshal(proto.ExecParams{
		Command: req.Command, Script: req.Script, TimeoutSec: timeout, Cwd: req.Cwd,
		Shell: req.Shell, Env: req.Env, System: req.System,
	})
	if err != nil {
		respondError(w, proto.Err(500, proto.CodeInternal, "encode params"))
		return
	}
	var audit map[string]string
	if req.System {
		audit = map[string]string{"system": "true"}
	}
	h.startSession(w, r, proto.KindExec, params, "exec.start", "exec.finish", nil, audit, nil, nil)
}
