package api

import (
	"encoding/json"
	"errors"
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"

	"xnc/proto"
	"xnc/server/internal/auth"
	"xnc/server/internal/db/sqlc"
)

func (h *handlers) listClusters(w http.ResponseWriter, r *http.Request) {
	u := auth.UserFrom(r.Context())
	rows, err := h.st.Q().ListClustersForUser(r.Context(), u.ID)
	if err != nil {
		respondError(w, proto.Err(500, proto.CodeInternal, "list clusters"))
		return
	}
	// role 供 Web/CLI 区分"我的角色"；personal 标记系统自动建的个人默认
	// cluster（徽标用）；member/node 计数随行（主从布局列表直显）。已删
	// cluster 已在查询层过滤。
	out := make([]map[string]any, 0, len(rows))
	for _, c := range rows {
		out = append(out, map[string]any{
			"id": c.ID, "name": c.Name, "personal": c.Personal, "role": c.Role,
			"memberCount": c.MemberCount, "nodeCount": c.NodeCount,
		})
	}
	respondJSON(w, 200, out)
}

// getCluster 处理 GET /api/clusters/{id}：任一成员可看（非成员 404，与
// listMembers 同一隐藏语义）；返回 {id,name,personal,memberCount,nodeCount}。
func (h *handlers) getCluster(w http.ResponseWriter, r *http.Request) {
	u := auth.UserFrom(r.Context())
	c, apiErr := h.resolveCluster(r, chi.URLParam(r, "id"))
	if apiErr != nil {
		respondError(w, apiErr)
		return
	}
	if _, err := h.st.Q().GetMemberRole(r.Context(), sqlc.GetMemberRoleParams{
		ClusterID: c.ID, UserID: u.ID,
	}); err != nil {
		respondError(w, proto.Err(404, proto.CodeClusterNotFound, "cluster not found"))
		return
	}
	memberCount, err := h.st.Q().CountClusterMembers(r.Context(), c.ID)
	if err != nil {
		respondError(w, proto.Err(500, proto.CodeInternal, "count members"))
		return
	}
	nodes, err := h.st.Q().CountNodesInCluster(r.Context(), c.ID)
	if err != nil {
		respondError(w, proto.Err(500, proto.CodeInternal, "count nodes"))
		return
	}
	respondJSON(w, 200, map[string]any{
		"id": c.ID, "name": c.Name, "personal": c.Personal,
		"memberCount": memberCount, "nodeCount": nodes,
	})
}

// renameCluster 处理 PATCH /api/clusters/{id}：owner-only 改名（cluster 唯一
// 可变属性）；撞名 400（与 createCluster 同语义）；审计 cluster.rename。
func (h *handlers) renameCluster(w http.ResponseWriter, r *http.Request) {
	c, apiErr := h.authorizeClusterOwner(r, chi.URLParam(r, "id"))
	if apiErr != nil {
		respondError(w, apiErr)
		return
	}
	u := auth.UserFrom(r.Context())
	var req struct{ Name string }
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Name == "" {
		respondError(w, proto.Err(400, proto.CodeInternal, "name required"))
		return
	}
	updated, err := h.st.Q().RenameCluster(r.Context(), sqlc.RenameClusterParams{
		ID: c.ID, Name: req.Name,
	})
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			respondError(w, proto.Err(400, proto.CodeInternal, "cluster name exists"))
			return
		}
		respondError(w, proto.Err(500, proto.CodeInternal, "rename cluster"))
		return
	}
	h.auditMember(r, u.ID, c.ID, "cluster.rename",
		map[string]string{"from": c.Name, "to": updated.Name})
	respondJSON(w, 200, map[string]any{"id": updated.ID, "name": updated.Name})
}

// maxClusterLimit 兜底（config 零值 = 默认 20）。
func (h *handlers) clusterLimit() int {
	if h.cfg.MaxClustersPerUser > 0 {
		return h.cfg.MaxClustersPerUser
	}
	return 20
}

func (h *handlers) createCluster(w http.ResponseWriter, r *http.Request) {
	u := auth.UserFrom(r.Context())
	var req struct{ Name string }
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Name == "" {
		respondError(w, proto.Err(400, proto.CodeInternal, "name required"))
		return
	}
	tx, err := h.st.Pool().Begin(r.Context())
	if err != nil {
		respondError(w, proto.Err(500, proto.CodeInternal, "tx"))
		return
	}
	defer tx.Rollback(r.Context()) //nolint:errcheck
	if _, err := tx.Exec(r.Context(),
		`SELECT pg_advisory_xact_lock(hashtextextended('cluster_limit:' || $1::text, 0))`, u.ID); err != nil {
		respondError(w, proto.Err(500, proto.CodeInternal, "lock"))
		return
	}
	q := sqlc.New(tx)
	if n, err := q.CountOwnedLiveClusters(r.Context(), u.ID); err != nil {
		respondError(w, proto.Err(500, proto.CodeInternal, "count clusters"))
		return
	} else if int(n) >= h.clusterLimit() {
		respondError(w, proto.Err(400, proto.CodeInternal, "cluster limit reached"))
		return
	}
	c, err := q.CreateCluster(r.Context(), sqlc.CreateClusterParams{
		ID: uuid.New(), Name: req.Name, OwnerID: u.ID, Personal: false,
	})
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			respondError(w, proto.Err(400, proto.CodeInternal, "cluster name exists"))
			return
		}
		respondError(w, proto.Err(500, proto.CodeInternal, "create cluster"))
		return
	}
	if err := q.AddMembership(r.Context(), sqlc.AddMembershipParams{
		ClusterID: c.ID, UserID: u.ID, Role: "owner",
	}); err != nil {
		respondError(w, proto.Err(500, proto.CodeInternal, "membership"))
		return
	}
	if err := tx.Commit(r.Context()); err != nil {
		respondError(w, proto.Err(500, proto.CodeInternal, "commit"))
		return
	}
	respondJSON(w, 201, map[string]any{"id": c.ID, "name": c.Name, "personal": false})
}
