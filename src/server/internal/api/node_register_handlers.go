package api

import (
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"strconv"

	"github.com/go-chi/chi/v5"

	"xnc/proto"
	"xnc/server/internal/auth"
	"xnc/server/internal/db/sqlc"
)

// registerReq：POST /api/clusters/{id}/nodes/register 请求体——与
// /api/agent/enroll 同形但不含 token（授权是调用者的用户 JWT）。Token 用指针
// 区分"字段存在"与"空值"：携带 token 字段（含空串）一律 400，防止两条注册
// 路径混用。
type registerReq struct {
	Token        *string `json:"token"`
	Hostname     string  `json:"hostname"`
	MachineID    string  `json:"machineId"`
	OSVersion    string  `json:"osVersion"`
	AgentVersion string  `json:"agentVersion"`
	PublicKey    string  `json:"publicKey"`
	Platform     string  `json:"platform"` // windows|linux（0007；空按 windows）
}

// userRegisterNode 处理 POST /api/clusters/{id}/nodes/register（spec §6.4 +
// RBAC 校准）：用户 JWT + cluster 角色门禁授权的节点注册：
//   - 非成员 → 404 CLUSTER_NOT_FOUND（统一防枚举）
//   - viewer → 403 FORBIDDEN（只读角色不可注册资产或覆盖公钥）
//   - operator → 允许注册新节点与幂等重注册；同 cluster 异 key 的 adopt 接管 → 403
//   - owner → 允许注册新节点、幂等重注册与同 cluster adopt（重绑公钥 + 逐出旧连接）
//   - 409 MACHINE_ID_CONFLICT：machineId 已注册于其他 cluster
func (h *handlers) userRegisterNode(w http.ResponseWriter, r *http.Request) {
	u := auth.UserFrom(r.Context())
	c, role, apiErr := h.authorizeClusterRole(r, chi.URLParam(r, "id"), "operator")
	if apiErr != nil {
		respondError(w, apiErr)
		return
	}
	var req registerReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		respondError(w, proto.Err(400, proto.CodeInternal, "bad request"))
		return
	}
	if req.Token != nil {
		respondError(w, proto.Err(400, proto.CodeInternal, "token field not accepted"))
		return
	}
	if req.Hostname == "" || req.MachineID == "" {
		respondError(w, proto.Err(400, proto.CodeInternal, "hostname and machineId required"))
		return
	}
	pub, err := base64.StdEncoding.DecodeString(req.PublicKey)
	if err != nil || len(pub) != ed25519.PublicKeySize {
		respondError(w, proto.Err(400, proto.CodeInternal, "bad public key"))
		return
	}
	// 跨 cluster 冲突（本 cluster 内的幂等/异 key 由 enrollNode 事务内处理）：
	// machineId 已属其他 cluster → 409，message 带冲突 cluster 名。
	if name, err := h.st.Q().GetMachineIDConflictCluster(r.Context(),
		sqlc.GetMachineIDConflictClusterParams{
			MachineID: req.MachineID, ClusterID: c.ID}); err == nil {
		respondError(w, proto.Err(409, proto.CodeMachineIDConflict,
			"machineId already registered in cluster "+strconv.Quote(name)))
		return
	}
	// allowAdopt 仅限 owner：覆写已有节点公钥并踢出旧在线连接属高危资产接管。
	allowAdopt := role == "owner"
	node, apiErr := h.enrollNode(r.Context(), c.ID, enrollReq{
		Hostname: req.Hostname, MachineID: req.MachineID,
		OSVersion: req.OSVersion, AgentVersion: req.AgentVersion,
		PublicKey: req.PublicKey, Platform: req.Platform,
	}, nil, allowAdopt, "register", pgUUID(u.ID))
	if apiErr != nil {
		respondError(w, apiErr)
		return
	}
	respondEnrolled(w, node)
}
