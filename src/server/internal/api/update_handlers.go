// update_handlers.go — 自更新 REST 面：admin 上传/灰度 + CLI latest/下载
// （用户 JWT）。
//
// 上传方是部署流水线（构建机 curl，admin JWT）——CLI 面向使用者不提供
// 上传命令。制品经 multipart/form-data：version、notes、setup（Inno Setup
// 安装器，固定制品名 setup.exe，设计 §4/§12）、cli（可选
// xnc-windows-amd64.exe）。服务端校验后入库（bytea，随 pgdata 备份走）。
package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"

	"xnc/proto"
	"xnc/server/internal/auth"
	"xnc/server/internal/db/sqlc"
)

const maxUploadBytes = 128 << 20 // setup+cli 合计上限

// adminUploadRelease — POST /api/admin/releases（multipart）。
// 终态形态（未上线直采，设计 §12/§14）：setup（Inno Setup 安装器，固定
// 制品名 setup.exe，MZ 魔数兜底校验）+ linux（xnc-linux-amd64.tar.gz，
// gzip 魔数校验，deploy/build-linux.ps1 产物）+ cli（可选
// xnc-windows-amd64.exe）/ cli-linux（可选裸 xnc 二进制，CLI 自更新用）。
// setup 与 linux 至少其一（平台化发布：单平台版本允许只带对应制品）。
// bundle 部件已随遗留更新通道退役——仍传入即 400 明确报错（bundle
// channel retired），避免流水线静默降级到坏形态。
func (h *handlers) adminUploadRelease(w http.ResponseWriter, r *http.Request) {
	u := auth.UserFrom(r.Context())
	if !u.IsAdmin {
		respondError(w, proto.Err(403, proto.CodeForbidden, "admin required"))
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxUploadBytes)
	if err := r.ParseMultipartForm(32 << 20); err != nil {
		respondError(w, proto.Err(400, proto.CodeInternal, "invalid multipart: "+err.Error()))
		return
	}
	defer r.MultipartForm.RemoveAll()
	version := r.FormValue("version")
	if version == "" {
		respondError(w, proto.Err(400, proto.CodeInternal, "version required"))
		return
	}
	notes := r.FormValue("notes")
	channel := r.FormValue("channel")
	if channel == "" {
		channel = "stable"
	}
	if channel != "stable" && channel != "dev" {
		respondError(w, proto.Err(400, proto.CodeInternal, "channel must be stable or dev"))
		return
	}

	if len(r.MultipartForm.File["bundle"]) > 0 {
		respondError(w, proto.Err(400, proto.CodeInternal, "bundle channel retired; upload setup.exe / linux tarball only"))
		return
	}

	// 先读取并校验所有上传制品，再在单一事务内写入 release 与全部制品，
	// 防止校验失败或中途写错留下半截 release。
	type pendingArtifact struct {
		name string
		data []byte
		sum  string
	}
	var artifacts []pendingArtifact
	readPart := func(field, name string) ([]byte, bool, *proto.APIError) {
		f, _, err := r.FormFile(field)
		if err != nil {
			return nil, false, nil
		}
		defer f.Close()
		b, rerr := io.ReadAll(io.LimitReader(f, maxUploadBytes+1))
		if rerr != nil {
			return nil, false, proto.Err(400, proto.CodeInternal, "read "+field+": "+rerr.Error())
		}
		if int64(len(b)) > maxUploadBytes {
			return nil, false, proto.Err(400, proto.CodeFileTooLarge, field+" exceeds upload limit")
		}
		return b, true, nil
	}

	if b, ok, aerr := readPart("setup", setupArtifactName); aerr != nil {
		respondError(w, aerr)
		return
	} else if ok {
		if len(b) < 2 || b[0] != 'M' || b[1] != 'Z' {
			respondError(w, proto.Err(400, proto.CodeInternal, "setup is not a Windows executable (MZ)"))
			return
		}
		s := sha256.Sum256(b)
		artifacts = append(artifacts, pendingArtifact{name: setupArtifactName, data: b, sum: hex.EncodeToString(s[:])})
	}

	if b, ok, aerr := readPart("linux", linuxArtifactName); aerr != nil {
		respondError(w, aerr)
		return
	} else if ok {
		if len(b) < 2 || b[0] != 0x1f || b[1] != 0x8b {
			respondError(w, proto.Err(400, proto.CodeInternal, "linux is not a gzip archive (1f 8b)"))
			return
		}
		s := sha256.Sum256(b)
		artifacts = append(artifacts, pendingArtifact{name: linuxArtifactName, data: b, sum: hex.EncodeToString(s[:])})
	}

	if len(artifacts) == 0 {
		respondError(w, proto.Err(400, proto.CodeInternal, "setup or linux file required"))
		return
	}

	if b, ok, aerr := readPart("cli", cliArtifactName); aerr != nil {
		respondError(w, aerr)
		return
	} else if ok {
		s := sha256.Sum256(b)
		artifacts = append(artifacts, pendingArtifact{name: cliArtifactName, data: b, sum: hex.EncodeToString(s[:])})
	}

	if b, ok, aerr := readPart("cli-linux", cliLinuxArtifactName); aerr != nil {
		respondError(w, aerr)
		return
	} else if ok {
		s := sha256.Sum256(b)
		artifacts = append(artifacts, pendingArtifact{name: cliLinuxArtifactName, data: b, sum: hex.EncodeToString(s[:])})
	}

	ctx := r.Context()
	tx, err := h.st.Pool().Begin(ctx)
	if err != nil {
		respondError(w, proto.Err(500, proto.CodeInternal, "begin tx"))
		return
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	q := h.st.Q().WithTx(tx)
	rel, err := q.CreateRelease(ctx, sqlc.CreateReleaseParams{Version: version, Notes: notes, Channel: channel})
	if err != nil {
		respondError(w, proto.Err(500, proto.CodeInternal, "create release: "+err.Error()))
		return
	}
	for _, a := range artifacts {
		if err := q.PutArtifact(ctx, sqlc.PutArtifactParams{
			ReleaseID: rel.ID, Name: a.name,
			Sha256: a.sum, Size: int64(len(a.data)), Data: a.data,
		}); err != nil {
			respondError(w, proto.Err(500, proto.CodeInternal, "store "+a.name+": "+err.Error()))
			return
		}
	}
	if err := tx.Commit(ctx); err != nil {
		respondError(w, proto.Err(500, proto.CodeInternal, "commit release: "+err.Error()))
		return
	}
	h.auditUser(u.ID, "release.upload", map[string]string{"version": version, "channel": channel})

	respondJSON(w, http.StatusCreated, map[string]any{
		"releaseId": rel.ID, "version": version,
	})
}

// adminListReleases — GET /api/admin/releases。
func (h *handlers) adminListReleases(w http.ResponseWriter, r *http.Request) {
	u := auth.UserFrom(r.Context())
	if !u.IsAdmin {
		respondError(w, proto.Err(403, proto.CodeForbidden, "admin required"))
		return
	}
	rels, err := h.st.Q().ListReleases(r.Context())
	if err != nil {
		respondError(w, proto.Err(500, proto.CodeInternal, err.Error()))
		return
	}
	out := make([]map[string]any, 0, len(rels))
	for _, rel := range rels {
		out = append(out, map[string]any{
			"id": rel.ID, "version": rel.Version, "notes": rel.Notes,
			"channel": rel.Channel, "createdAt": rel.CreatedAt,
		})
	}
	respondJSON(w, http.StatusOK, out)
}

// adminDeleteRelease — DELETE /api/admin/releases/{id}。
// 删除 release 及其制品（release_artifacts 外键 ON DELETE CASCADE），latest
// 由 GetLatestReleaseByChannel 按 created_at 自动回落到剩余的最新版本。
// 删除无强约束：节点 pin（target_release 按版本字符串）指向被删版本时，
// targetReleaseFor 的 GetReleaseByVersion 查询失败即自然回退频道最新——允许
// 删、latest 回落是刻意语义（清理坏版本/历史版本用）。
func (h *handlers) adminDeleteRelease(w http.ResponseWriter, r *http.Request) {
	u := auth.UserFrom(r.Context())
	if !u.IsAdmin {
		respondError(w, proto.Err(403, proto.CodeForbidden, "admin required"))
		return
	}
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		respondError(w, proto.Err(404, "NOT_FOUND", "release not found"))
		return
	}
	n, err := h.st.Q().DeleteRelease(r.Context(), id)
	if err != nil {
		respondError(w, proto.Err(500, proto.CodeInternal, err.Error()))
		return
	}
	if n == 0 {
		respondError(w, proto.Err(404, "NOT_FOUND", "release not found"))
		return
	}
	h.auditUser(u.ID, "release.delete", map[string]string{"releaseId": id.String()})
	w.WriteHeader(http.StatusNoContent)
}

// adminRollout — POST /api/admin/rollout：
//
//	{version, nodeId}                    pin 节点到版本 + 强制推送
//	{nodeId, channel: "dev"}             切节点频道 + 强制推送（新频道的最新）
//	{unpin: true}                        清除所有 pin（跟随频道最新）
func (h *handlers) adminRollout(w http.ResponseWriter, r *http.Request) {
	u := auth.UserFrom(r.Context())
	if !u.IsAdmin {
		respondError(w, proto.Err(403, proto.CodeForbidden, "admin required"))
		return
	}
	var req struct {
		Version string `json:"version"`
		NodeID  string `json:"nodeId"`
		Channel string `json:"channel"`
		Unpin   bool   `json:"unpin"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req); err != nil {
		respondError(w, proto.Err(400, proto.CodeInternal, "invalid body"))
		return
	}
	ctx := r.Context()

	if req.Unpin {
		if err := h.clearAllPins(ctx); err != nil {
			respondError(w, proto.Err(500, proto.CodeInternal, err.Error()))
			return
		}
		h.auditUser(u.ID, "release.rollout.unpin", map[string]string{})
		respondJSON(w, http.StatusOK, map[string]any{"unpinned": true})
		return
	}

	if req.NodeID == "" {
		respondError(w, proto.Err(400, proto.CodeInternal, "nodeId required"))
		return
	}
	nodeID, err := uuid.Parse(req.NodeID)
	if err != nil {
		respondError(w, proto.Err(400, proto.CodeInternal, "invalid nodeId"))
		return
	}

	// 频道切换（可选，与版本 pin 可同时使用）。
	if req.Channel != "" {
		if req.Channel != "stable" && req.Channel != "dev" {
			respondError(w, proto.Err(400, proto.CodeInternal, "channel must be stable or dev"))
			return
		}
		if err := h.st.Q().SetNodeChannel(ctx, sqlc.SetNodeChannelParams{
			ID: nodeID, Channel: req.Channel,
		}); err != nil {
			respondError(w, proto.Err(500, proto.CodeInternal, err.Error()))
			return
		}
	}

	if req.Version == "" {
		// 仅切频道：不 pin，让节点跟随新频道的最新。
		offered := false
		if nc := h.reg.Get(nodeID.String()); nc != nil {
			node, err := h.st.Q().GetNodeByID(ctx, nodeID)
			if err == nil {
				h.maybeOfferUpdate(ctx, nodeID, node.AgentVersion, nc.Send)
				offered = true
			}
		}
		h.auditUser(u.ID, "release.rollout", map[string]string{"nodeId": req.NodeID, "channel": req.Channel})
		respondJSON(w, http.StatusOK, map[string]any{"channel": req.Channel, "nodeId": req.NodeID, "offeredNow": offered})
		return
	}

	if _, err := h.st.Q().GetReleaseByVersion(ctx, req.Version); err != nil {
		respondError(w, proto.Err(404, "NOT_FOUND", "release not found"))
		return
	}
	if err := h.st.Q().SetNodeTargetRelease(ctx, sqlc.SetNodeTargetReleaseParams{
		ID: nodeID, TargetRelease: pgText(req.Version),
	}); err != nil {
		respondError(w, proto.Err(500, proto.CodeInternal, err.Error()))
		return
	}

	// 强制即时推送：节点在线则立刻下发。
	offered := false
	if nc := h.reg.Get(nodeID.String()); nc != nil {
		node, err := h.st.Q().GetNodeByID(ctx, nodeID)
		if err == nil {
			h.maybeOfferUpdate(ctx, nodeID, node.AgentVersion, nc.Send)
			offered = true
		}
	}
	h.auditUser(u.ID, "release.rollout", map[string]string{"nodeId": req.NodeID, "version": req.Version, "channel": req.Channel})
	respondJSON(w, http.StatusOK, map[string]any{"pinned": req.Version, "nodeId": req.NodeID, "offeredNow": offered})
}

// clearAllPins — v1 的 unpin：清除全部节点 target_release（跟随最新）。
func (h *handlers) clearAllPins(ctx context.Context) error {
	_, err := h.st.Pool().Exec(ctx, `UPDATE nodes SET target_release = NULL`)
	return err
}

// pgText — string → pgtype.Text。
func pgText(s string) pgtype.Text { return pgtype.Text{String: s, Valid: true} }

// cliArtifactFor — CLI 制品名按平台（os=windows 默认，向后兼容旧 CLI 不带
// os 参数的请求）。
func cliArtifactFor(osName string) string {
	if osName == "linux" {
		return cliLinuxArtifactName
	}
	return cliArtifactName
}

// cliLatest — GET /api/cli/latest?channel=&os=（用户 JWT）：CLI 自更新元信息。
func (h *handlers) cliLatest(w http.ResponseWriter, r *http.Request) {
	channel := r.URL.Query().Get("channel")
	if channel == "" {
		channel = "stable"
	}
	rel, err := h.st.Q().GetLatestReleaseByChannel(r.Context(), channel)
	if err != nil {
		respondError(w, proto.Err(404, "NOT_FOUND", "no releases"))
		return
	}
	art, err := h.st.Q().GetArtifactMeta(r.Context(), sqlc.GetArtifactMetaParams{
		ReleaseID: rel.ID, Name: cliArtifactFor(r.URL.Query().Get("os"))})
	if err != nil {
		respondError(w, proto.Err(404, "NOT_FOUND", "no cli artifact in latest release"))
		return
	}
	respondJSON(w, http.StatusOK, map[string]any{
		"version": rel.Version, "sha256": art.Sha256, "size": art.Size, "channel": channel,
	})
}

// cliDownload — GET /api/cli/download?channel=&os=（用户 JWT）：CLI 二进制。
func (h *handlers) cliDownload(w http.ResponseWriter, r *http.Request) {
	channel := r.URL.Query().Get("channel")
	if channel == "" {
		channel = "stable"
	}
	rel, err := h.st.Q().GetLatestReleaseByChannel(r.Context(), channel)
	if err != nil {
		respondError(w, proto.Err(404, "NOT_FOUND", "no releases"))
		return
	}
	art, err := h.st.Q().GetArtifact(r.Context(), sqlc.GetArtifactParams{
		ReleaseID: rel.ID, Name: cliArtifactFor(r.URL.Query().Get("os"))})
	if err != nil {
		respondError(w, proto.Err(404, "NOT_FOUND", "no cli artifact"))
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("X-Xnc-Sha256", art.Sha256)
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(art.Data)
}
