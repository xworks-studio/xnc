package api

import (
	"context"
	"net/http"
	"sort"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"xnc/proto"
	"xnc/server/internal/auth"
	"xnc/server/internal/db/sqlc"
)

type activeSessionDTO struct {
	ID           string    `json:"id"`
	Kind         string    `json:"kind"`
	NodeID       string    `json:"node_id"`
	NodeName     string    `json:"node_name"`
	UserID       string    `json:"user_id"`
	UserEmail    string    `json:"user_email"`
	StartedAt    time.Time `json:"started_at"`
	LastActivity time.Time `json:"last_activity"`
	RelayRouted  bool      `json:"relay_routed"`
}

// adminListSessions 处理 GET /api/admin/sessions：admin-only，返回当前活跃
// 会话快照（附带可读节点名与用户邮箱），支撑 Monitor 页“人机共驾”实时观测与
// 管理员一键急停。
func (h *handlers) adminListSessions(w http.ResponseWriter, r *http.Request) {
	u := auth.UserFrom(r.Context())
	if !u.IsAdmin {
		respondError(w, proto.Err(403, proto.CodeForbidden, "admin required"))
		return
	}
	list := h.sess.ListActive()
	sort.Slice(list, func(i, j int) bool {
		return list[i].StartedAt.After(list[j].StartedAt)
	})

	// 批量查询节点名与用户邮箱（消除 N+1 查库）。
	nodeIDSet := map[uuid.UUID]struct{}{}
	userIDSet := map[uuid.UUID]struct{}{}
	for _, s := range list {
		nodeIDSet[s.NodeID] = struct{}{}
		userIDSet[s.UserID] = struct{}{}
	}
	nodeIDs := make([]uuid.UUID, 0, len(nodeIDSet))
	for id := range nodeIDSet {
		nodeIDs = append(nodeIDs, id)
	}
	userIDs := make([]uuid.UUID, 0, len(userIDSet))
	for id := range userIDSet {
		userIDs = append(userIDs, id)
	}
	nodeNames := map[uuid.UUID]string{}
	userEmails := map[uuid.UUID]string{}
	if h.st != nil {
		if len(nodeIDs) > 0 {
			if rows, err := h.st.Q().GetNodesByIDs(r.Context(), nodeIDs); err == nil {
				for _, n := range rows {
					nodeNames[n.ID] = n.Name
				}
			}
		}
		if len(userIDs) > 0 {
			if rows, err := h.st.Q().GetUsersByIDs(r.Context(), userIDs); err == nil {
				for _, usr := range rows {
					userEmails[usr.ID] = usr.Email
				}
			}
		}
	}
	out := make([]activeSessionDTO, 0, len(list))
	for _, s := range list {
		out = append(out, activeSessionDTO{
			ID:           s.ID,
			Kind:         s.Kind,
			NodeID:       s.NodeID.String(),
			NodeName:     nodeNames[s.NodeID],
			UserID:       s.UserID.String(),
			UserEmail:    userEmails[s.UserID],
			StartedAt:    s.StartedAt,
			LastActivity: s.LastActivity,
			RelayRouted:  s.RelayRouted,
		})
	}
	respondJSON(w, http.StatusOK, out)
}

// adminKillSession 处理 DELETE /api/admin/sessions/{id}：admin-only，立即终止
// 指定活跃会话（含 relay 侧墓碑与双腿断连 + agent SESSION_CLOSE），并记审计。
func (h *handlers) adminKillSession(w http.ResponseWriter, r *http.Request) {
	u := auth.UserFrom(r.Context())
	if !u.IsAdmin {
		respondError(w, proto.Err(403, proto.CodeForbidden, "admin required"))
		return
	}
	sid := chi.URLParam(r, "id")
	if sid == "" || !h.sess.Has(sid) {
		respondError(w, proto.Err(404, proto.CodeSessionNotFound, "session not found"))
		return
	}
	h.sess.NotifyClose(sid, "admin-killed")
	if h.st != nil {
		actx, acancel := context.WithTimeout(context.Background(), auditInsertTimeout)
		defer acancel()
		_ = h.st.Q().InsertAuditLog(actx, sqlc.InsertAuditLogParams{
			UserID:   pgUUID(u.ID),
			Action:   "session.kill",
			Metadata: mustJSON(map[string]string{"sessionId": sid, "reason": "admin-killed"}),
		})
	}
	w.WriteHeader(http.StatusNoContent)
}
