// session_dispatch.go — 统一会话创建与分发编排（exec/shell/file/tunnel/desktop/
// computer-use 共享路径）：RBAC 校验 → session.Manager.Create → 外置 relay
// sdata 路由（含旧 CLI UA 门禁回落）→ 装配 finish/notify 钩子 → 控制连接下发
// SESSION_OPEN → 异步审计 → 202 响应。
package api

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"

	"xnc/proto"
	"xnc/server/internal/auth"
	"xnc/server/internal/db/sqlc"
	"xnc/server/internal/session"
)

const (
	// auditInsertTimeout：审计写入用独立 background ctx，不用 r.Context()。
	// start 写入发生在 SESSION_OPEN 已下发之后——客户端此刻断连即取消
	// r.Context()，start 行会丢；finish 更是在 POST 返回很久之后才触发。
	auditInsertTimeout = 5 * time.Second
	// sessionTicketTTL（Stage B）：会话数据腿 sdata 票据有效期——只在双侧
	// 拨号窗口消费（会话建立后票据不再校验），1h 覆盖重试/晚拨余量。
	sessionTicketTTL = time.Hour
)

// clientSupportsRelayWS 判定请求方能否消费绝对 wss:// 会话 URL（relay
// 数据面，Stage B）。已知缺口：旧 xnc-cli 把 websocketUrl 当相对路径与
// server 拼接（绝对 URL 必坏）——旧 CLI 无自定义 UA（Go 默认 UA）。
// 判定：xnc-cli/<0.3.1 或 Go 默认 UA → 旧路径；其余（≥0.3.1 的 CLI、
// 浏览器等）→ relay。
func clientSupportsRelayWS(r *http.Request) bool {
	ua := r.Header.Get("User-Agent")
	if strings.HasPrefix(ua, "xnc-cli/") {
		ver := strings.TrimPrefix(ua, "xnc-cli/")
		return compareSemver(ver, "0.3.1") >= 0
	}
	return ua != "" && !strings.HasPrefix(ua, "Go-http-client/")
}

// compareSemver 粗粒度语义版本比较（点分数字段逐段；解析失败按相等
// 处理——门禁偏保守侧由调用方兜底）。
func compareSemver(a, b string) int {
	pa := strings.Split(a, ".")
	pb := strings.Split(b, ".")
	for i := 0; i < len(pa) || i < len(pb); i++ {
		var va, vb int
		if i < len(pa) {
			va, _ = strconv.Atoi(pa[i])
		}
		if i < len(pb) {
			vb, _ = strconv.Atoi(pb[i])
		}
		if va != vb {
			if va < vb {
				return -1
			}
			return 1
		}
	}
	return 0
}

// relaySessionEndpoint 为节点选 relay 数据腿端点（sdata 传输候选）。同一
// pool.AssignData 的节点粘性语义与桌面媒体独立。无 = 主站旧路径。
func (h *handlers) relaySessionEndpoint(nodeID string) (ep, relayID string, ok bool) {
	if h.pool == nil {
		return "", "", false
	}
	a, ok := h.pool.AssignData(nodeID) // 仅含宣告 sdata 的 relay（粘性独立于媒体）
	if !ok {
		return "", "", false
	}
	for _, e := range a.Endpoints {
		if e.Transport == "sdata" && e.Host != "" && e.Port > 0 {
			return net.JoinHostPort(e.Host, strconv.Itoa(e.Port)), a.RelayID, true
		}
	}
	return "", "", false
}

func pgUUID(id uuid.UUID) pgtype.UUID { return pgtype.UUID{Bytes: id, Valid: true} }

func mustJSON(v any) []byte {
	b, _ := json.Marshal(v)
	return b
}

// requireSystemRole 校验 system 令牌请求的 owner 身份（403 已写出时返回 false；
// 节点不存在统一 404，不泄漏存在性）。
func (h *handlers) requireSystemRole(w http.ResponseWriter, r *http.Request) bool {
	nodeID, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		respondError(w, proto.Err(404, proto.CodeNodeNotFound, "node not found"))
		return false
	}
	_, ok := h.requireMinRole(w, r, nodeID, "owner")
	return ok
}

// startSession 是 exec/shell/file/tunnel/desktop/computer-use 共享的会话创建路径：
// RBAC（requireMinRole "operator"）→ Create（双侧 token）→ 装配 finish/notify
// 钩子 → 经控制连接下发 SESSION_OPEN → 审计 openAction → 202。
// extra（可 nil）并入 202 响应体（desktop 的 relay 端点/票据等 kind 特有
// 字段；绝不入审计——票据不得落审计行）。auditExtra（可 nil）并入 open
// 审计 metadata（exec/shell 的 system=true 标记）。
// extraFn（可 nil）：Create 之后按结果追加响应字段（desktop 的 lease 判定）。
// 返回 (result, true) 表示已写 202；false 表示已写错误响应。
func (h *handlers) startSession(w http.ResponseWriter, r *http.Request,
	kind string, params json.RawMessage, openAction, closeAction string,
	extra map[string]any, auditExtra map[string]string,
	extraFn func(res *session.CreateResult) map[string]any,
	finishExtra func(sessionID, reason string),
) (*session.CreateResult, bool) {
	return h.startSessionWithMinRole(w, r, "operator", kind, params, openAction, closeAction,
		extra, auditExtra, extraFn, finishExtra)
}

// startSessionWithMinRole 允许调用方指定最低角色（如 desktopStart 放行 viewer
// 只读观战，且在 desktop 创建时自动按真实角色跳过 viewer 的输入 lease 授予）。
func (h *handlers) startSessionWithMinRole(w http.ResponseWriter, r *http.Request,
	minRole, kind string, params json.RawMessage, openAction, closeAction string,
	extra map[string]any, auditExtra map[string]string,
	extraFn func(res *session.CreateResult) map[string]any,
	finishExtra func(sessionID, reason string),
) (*session.CreateResult, bool) {
	nodeID, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		respondError(w, proto.Err(404, proto.CodeNodeNotFound, "node not found"))
		return nil, false
	}
	// RBAC：按 minRole 判定；非成员 404、角色不足 403 由 requireMinRoleWithRole 统一写出。
	_, role, ok := h.requireMinRoleWithRole(w, r, nodeID, minRole)
	if !ok {
		return nil, false
	}
	return h.startSessionForNode(w, r, nodeID, role, kind, params, openAction, closeAction,
		extra, auditExtra, extraFn, finishExtra)
}

// startSessionForNode 在调用方已完成 RBAC 检查后执行会话创建、路由与分发（避免 desktopStart 重复查库）。
func (h *handlers) startSessionForNode(w http.ResponseWriter, r *http.Request,
	nodeID uuid.UUID, role, kind string, params json.RawMessage, openAction, closeAction string,
	extra map[string]any, auditExtra map[string]string,
	extraFn func(res *session.CreateResult) map[string]any,
	finishExtra func(sessionID, reason string),
) (*session.CreateResult, bool) {
	u := auth.UserFrom(r.Context())
	var clusterID pgtype.UUID
	if h.st != nil {
		if n, err := h.st.Q().GetNodeByID(r.Context(), nodeID); err == nil {
			clusterID = pgUUID(n.ClusterID)
		}
	}
	// Create 内部检查 reg.Online：节点无控制连接 → 409 NODE_OFFLINE。
	var res *session.CreateResult
	var apiErr *proto.APIError
	if kind == proto.KindDesktop {
		allowLease := roleRank[role] >= roleRank["operator"]
		res, apiErr = h.sess.CreateDesktop(nodeID, u.ID, params, allowLease)
	} else {
		res, apiErr = h.sess.Create(nodeID, u.ID, kind, params)
	}
	if apiErr != nil {
		respondError(w, apiErr)
		return nil, false
	}

	// relay 数据面（2026-09-11 Stage B）：exec/shell/file/tunnel/CU 的会话
	// 双腿改经外置 relay 的 session router（sdata 票据即凭证）。
	var relayFinish func()
	agentWSURL := wsBaseURL(r) + "/api/agent/session?token=" + res.AgentToken
	clientWSURL := "/api/session/" + res.Session.ID + "?token=" + res.ClientToken
	if kind != proto.KindDesktop && clientSupportsRelayWS(r) {
		if ep, rid, ok := h.relaySessionEndpoint(nodeID.String()); ok {
			atok, aerr := h.rtvSign.SessionDataTicket(res.Session.ID, nodeID.String(), rid, "agent", sessionTicketTTL)
			ctok, cerr := h.rtvSign.SessionDataTicket(res.Session.ID, nodeID.String(), rid, "client", sessionTicketTTL)
			if aerr == nil && cerr == nil {
				agentWSURL = "wss://" + ep + "/api/agent/session?token=" + atok
				clientWSURL = "wss://" + ep + "/api/session/" + res.Session.ID + "?token=" + ctok
				h.sess.MarkRelayRouted(res.Session.ID)
				relayFinish = func() {
					h.pool.SessionKill(rid, nodeID.String(), res.Session.ID, "session-end")
				}
				slog.Info("session routed via relay", "kind", kind, "session", res.Session.ID, "relay", rid)
			} else {
				slog.Error("relay: session ticket mint failed; falling back to main-site legs", "err", errors.Join(aerr, cerr))
			}
		}
	}

	// 控制连接下发 SESSION_OPEN；失败直接回收会话（未下发成功时不记伪 close 审计）。
	nodeConn := h.reg.Get(nodeID.String())
	if nodeConn == nil || nodeConn.Send == nil {
		h.sess.NotifyClose(res.Session.ID, "node-offline")
		respondError(w, proto.Err(409, proto.CodeNodeOffline, "node is offline"))
		return nil, false
	}
	openMsg, err := proto.NewMsg(proto.TypeSessionOpen, proto.SessionOpen{
		SessionID: res.Session.ID, Kind: kind, Params: res.Session.Params,
		AgentToken: res.AgentToken,
		WsURL:      agentWSURL,
		ExpiresAt:  res.ExpiresAt,
	})
	if err != nil {
		h.sess.NotifyClose(res.Session.ID, "internal")
		respondError(w, proto.Err(500, proto.CodeInternal, "encode session open"))
		return nil, false
	}
	if err := nodeConn.Send(openMsg); err != nil {
		h.sess.NotifyClose(res.Session.ID, "node-offline")
		respondError(w, proto.Err(409, proto.CodeNodeOffline, "node is offline"))
		return nil, false
	}

	// 下发成功后再装配 finish/notify 钩子并记录 open 审计。
	h.sess.SetFinishFn(res.Session, func(reason string) {
		ctx, cancel := context.WithTimeout(context.Background(), auditInsertTimeout)
		defer cancel()
		_ = h.st.Q().InsertAuditLog(ctx, sqlc.InsertAuditLogParams{
			UserID: pgUUID(u.ID), ClusterID: clusterID, NodeID: pgUUID(nodeID), Action: closeAction,
			Metadata: mustJSON(map[string]string{
				"reason": reason, "kind": kind, "sessionId": res.Session.ID,
			}),
		})
		if relayFinish != nil {
			relayFinish()
		}
		if finishExtra != nil {
			finishExtra(res.Session.ID, reason)
		}
	})
	h.sess.SetNotifyFn(res.Session, func(sc proto.SessionClose) error {
		if nc := h.reg.Get(nodeID.String()); nc != nil && nc.Send != nil {
			msg, err := proto.NewMsg(proto.TypeSessionClose, sc)
			if err != nil {
				return err
			}
			return nc.Send(msg)
		}
		return nil
	})

	actx, acancel := context.WithTimeout(context.Background(), auditInsertTimeout)
	defer acancel()
	meta := map[string]string{"kind": kind, "sessionId": res.Session.ID}
	for k, v := range auditExtra {
		meta[k] = v
	}
	_ = h.st.Q().InsertAuditLog(actx, sqlc.InsertAuditLogParams{
		UserID: pgUUID(u.ID), ClusterID: clusterID, NodeID: pgUUID(nodeID), Action: openAction,
		Metadata: mustJSON(meta),
	})
	// AgentToken 绝不进 REST 响应；client 拿到的 token 是一次性 ClientToken。
	body := map[string]any{
		"sessionId":    res.Session.ID,
		"token":        res.ClientToken,
		"expiresAt":    res.ExpiresAt,
		"websocketUrl": clientWSURL,
	}
	for k, v := range extra {
		body[k] = v
	}
	if extraFn != nil {
		for k, v := range extraFn(res) {
			body[k] = v
		}
	}
	respondJSON(w, 202, body)
	return res, true
}
