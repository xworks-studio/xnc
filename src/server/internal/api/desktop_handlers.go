package api

import (
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strconv"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"xnc/proto"
	"xnc/rtv"
	"xnc/server/internal/auth"
	"xnc/server/internal/session"
)

// desktopBodyMaxBytes：desktop 请求体上限 4KB——wtsSession 一个字段远小于
// 此，先于解码生效，杜绝无限缓冲。
const desktopBodyMaxBytes = 4 * 1024

// viewerTicketTTL viewer 张票有效期上限（relay-plane spec §3.1：与会话
// 生命周期对齐；撤销靠墓碑，不靠短 exp）。
const viewerTicketTTL = 24 * time.Hour

// desktopReq 是客户端可影响的**白名单全集**：wtsSession。
// StreamEndpoint/HostToken 等安全敏感字段绝不从客户端接受——endpoint 只
// 来自 server config（XNC_RTV_ENDPOINT），HostToken 只来自签发器的
// per-(node,relay) 表（经 SESSION_OPEN→agent→core→stdin 下发到 xnc-host）。
// 未知字段经 json.Decode 默认忽略，等效剥离。
type desktopReq struct {
	WTSSession uint32 `json:"wtsSession"`
}

// desktopStart 处理 POST /api/nodes/{id}/desktop（RTV，relay-plane P1）：
// ① RTV endpoint 检查——XNC_RTV_ENDPOINT 未配置时 503 RTV_UNCONFIGURED；
// ② 4KB 体上限 + 白名单解码；
// ③ host 张票签发/复用（(node,relay) 粒度字节等值——core StartCapture
// 幂等复用运行中的 host，同节点第二个 viewer 不得触发换血）；
// ④ 服务端构造 DesktopParams（StreamEndpoint/HostToken/WTSSession）；
// ⑤ 委托 startSession（RBAC、并发上限、审计同现状）；
// ⑥ 202 响应：viewer 张票（会话粒度，覆盖 token 字段）+ viewer 腿地址 +
// lease 判定 + 被动首约；会话终局经 finishExtra 触发 relay 撤销（墓碑+
// 断连，spec §3.4）。
func (h *handlers) desktopStart(w http.ResponseWriter, r *http.Request) {
	if h.rtvSign == nil {
		respondError(w, proto.Err(503, proto.CodeRtvUnconfigured,
			"desktop sessions require RTV; ticket signer unavailable"))
		return
	}
	if !h.cfg.RTVEmbedded {
		// relay-only（2026-09-11 主站缩减默认形态）：媒体只经外置 relay，
		// 主站不跑 relay-0。签发器与 pool 在 router 恒装配，此处无需再检。
	} else if h.cfg.RTVStreamEndpoint == "" || h.rtv == nil {
		respondError(w, proto.Err(503, proto.CodeRtvUnconfigured,
			"desktop sessions require RTV; server has no XNC_RTV_ENDPOINT configuration"))
		return
	}
	nodeUUID, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		respondError(w, proto.Err(404, proto.CodeNodeNotFound, "node not found"))
		return
	}
	// 放行 viewer+ 只读观战：viewer 获 view-only 票据（cap.control=false,
	// cap.input=false，由 relay 离线硬拦截键鼠输入与 takeControl）；
	// operator/owner 获完整控制能力。
	_, role, ok := h.requireMinRoleWithRole(w, r, nodeUUID, "viewer")
	if !ok {
		return
	}
	canControl := roleRank[role] >= roleRank["operator"]

	r.Body = http.MaxBytesReader(w, r.Body, desktopBodyMaxBytes)
	var req desktopReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil && err != io.EOF {
		respondError(w, proto.Err(400, proto.CodeInternal, "bad request"))
		return
	}

	nodeID := chi.URLParam(r, "id")

	// relay-plane 分配：node-sticky + 负载打分选外部中继。内嵌模式下池空/
	// 全不合格回落 relay-0（旧行为）；relay-only 模式池空 = 503（主站不跑
	// 媒体，无 relay 即无桌面）。rid 决定两张票的归属与 StreamEndpoint。
	rid := rtv.EmbeddedRelayID
	assignRelayID := rtv.EmbeddedRelayID
	assignRegion := "embedded"
	var candidates []proto.EndpointDesc
	if h.pool != nil {
		if a, ok := h.pool.Assign(nodeID); ok {
			rid = a.RelayID
			assignRelayID = a.RelayID
			assignRegion = a.Region
			candidates = a.Endpoints
		} else if !h.cfg.RTVEmbedded {
			respondError(w, proto.Err(503, proto.CodeRtvNoRelay,
				"no relay available: register/approve an xnc-relay (server runs relay-only, XNC_RTV_EMBEDDED=false)"))
			return
		}
	} else if !h.cfg.RTVEmbedded {
		respondError(w, proto.Err(503, proto.CodeRtvNoRelay, "no relay pool available"))
		return
	}
	hostLeg := h.cfg.RTVStreamEndpoint
	if rid != rtv.EmbeddedRelayID {
		if hl := relayHostLeg(candidates); hl != "" {
			hostLeg = hl
		}
	}

	hostToken := h.rtvSign.HostTicketFor(nodeID, rid)
	// host leg 证书校验：外置 relay = 从其注册端点取 wt 候选的 certSha256
	// 钉扎（自签证书 + 指纹，host 侧 rustls PinnedCertVerifier 按指纹校验，
	// 2026-09-11 收紧——此前对外置 relay 恒 TLSInsecure 属过渡态）；域名
	// +CA 证书的 relay 不带 certSha256，host 走系统根校验。内嵌 relay-0
	// 按 server 证书形态（ACME/文件对 = Web PKI；dev 自签 = 显式
	// XNC_RTV_INSECURE_TLS）。
	certSHA := candidateCertSHA(candidates)
	params, err := json.Marshal(proto.DesktopParams{
		StreamEndpoint: hostLeg,   // relay-0 = server config；外部 = 归属 relay 的 host 腿
		HostToken:      hostToken, // 签发器 (node,relay) 表；绝不回显给客户端
		WTSSession:     req.WTSSession,
		TLSInsecure:    h.cfg.RTVInsecureTLS,
		CertSHA256:     certSHA,
	})
	if err != nil {
		respondError(w, proto.Err(500, proto.CodeInternal, "encode params"))
		return
	}

	// viewer 腿地址按请求同源推导（生产 = xnc.app 经 caddy/UDP443；dev =
	// 本机直连）。HostToken/StreamEndpoint 的 endpoint 形态可不同（endpoint
	// 是 host 腿 QUIC 地址，可能经独立端口映射）。
	wtHost := r.Host
	if p := h.cfg.RTVWTPublicPort; p != "" {
		// 过渡期非规范 WT 端口（UDP443 受限时）：替换 URL 的端口部分。
		if h := hostOnly(r.Host); h != "" {
			wtHost = h + ":" + p
		}
	}
	// 候选 = 同一 relay 的传输变体（relay-plane spec §3.2：跨 relay 盲试是
	// 死路——host 单宿主）。外部 relay 用注册端点；relay-0 按请求同源推导。
	// 兼容字段 wtUrl/wsUrl = 首个对应传输候选的派生 URL（旧 web 零改动）。
	var wtURL, wsURL string
	if rid != rtv.EmbeddedRelayID {
		ordered := orderCandidates(candidates)
		// 标注归属中继（观测信息；web 统计面板展示当前中继）。DisplayHost
		// 取该 relay 的 sdata 端点域名——媒体腿连接本身仍走裸 IP（自签钉扎
		// + 不受域名级拦截），域名仅供面板展示域名形 URL。
		displayHost := relayDisplayHost(candidates)
		for i := range ordered {
			ordered[i].RelayID = assignRelayID
			ordered[i].Region = assignRegion
			ordered[i].DisplayHost = displayHost
		}
		candidates = ordered
		wtHostPort := candidateHostPort(ordered, "wt")
		if wtHostPort != "" {
			wtURL = "https://" + wtHostPort + "/wt"
		}
		if wsHostPort := candidateHostPort(ordered, "ws"); wsHostPort != "" {
			wsURL = "wss://" + wsHostPort + "/ws"
		}
	} else {
		wtURL = "https://" + wtHost + "/wt"
		wsURL = "wss://" + r.Host + "/ws"
		host, _, _ := net.SplitHostPort(r.Host)
		if host == "" {
			host = r.Host
		}
		wtPort := 443
		if p := h.cfg.RTVWTPublicPort; p != "" {
			if n, err := strconv.Atoi(p); err == nil {
				wtPort = n
			}
		}
		candidates = []proto.EndpointDesc{
			{Transport: "wt", Host: host, Port: wtPort, Path: "/wt",
				RelayID: rtv.EmbeddedRelayID, Region: "embedded"},
			{Transport: "ws", Host: host, Port: 443, Path: "/ws",
				RelayID: rtv.EmbeddedRelayID, Region: "embedded"},
		}
	}

	name := h.viewerName(r)
	var auditExtra map[string]string
	if !canControl {
		auditExtra = map[string]string{"viewOnly": "true"}
	}
	h.startSessionForNode(w, r, nodeUUID, role, proto.KindDesktop, params, "desktop.open", "desktop.close",
		map[string]any{"wtUrl": wtURL, "wsUrl": wsURL, "viewOnly": !canControl},
		auditExtra,
		func(res *session.CreateResult) map[string]any {
			out := map[string]any{"lease": map[string]any{
				// lease 判定随 202 下发（manager 侧簿记，granted=false =
				// view-only 提示；实际门控以 relay 仲裁机的 controlState 为准）。
				"granted": res.LeaseGranted, "leaseId": res.LeaseID,
			}}
			// viewer 张票（会话粒度）按真实角色写入能力位：viewer 角色
			// control=false, input=false（relay 侧离线硬门控）；operator+ 恒 true。
			vtok, err := h.rtvSign.ViewerTicket(res.Session.ID, nodeID,
				rid, name, canControl, canControl, viewerTicketTTL)
			if err != nil {
				slog.Error("rtv: mint viewer ticket failed", "err", err)
				return out
			}
			out["token"] = vtok
			// 被动首约（仅对具备控制权的 operator+ 且刚获得 lease 的会话授予；
			// viewer 只读会话永不授予控制权）。
			if canControl && res.LeaseGranted {
				if rid == rtv.EmbeddedRelayID {
					if h.rtv != nil {
						h.rtv.Hub.Arbiter().Grant(nodeID, res.Session.ID, name)
					}
				} else if h.pool != nil {
					h.pool.SessionGrant(rid, nodeID, res.Session.ID, name)
				}
			}
			out["candidates"] = candidates
			return out
		},
		func(sessionID, reason string) {
			// 会话终局 → 归属 relay 撤销：墓碑（防可重放票复活）+ 断连
			// （spec §3.4）。外部 relay 经控制连接下发；relay-0 进程内直调。
			if rid != rtv.EmbeddedRelayID {
				h.pool.SessionKill(rid, nodeID, sessionID, reason)
			} else {
				h.rtv.KillSession(nodeID, sessionID, reason)
			}
		})
}

// viewerName 解析当前用户的显示名（直接使用 auth.Middleware 已加载的用户行，
// 避免重复查询数据库）。回退 email。
func (h *handlers) viewerName(r *http.Request) string {
	u := auth.UserFrom(r.Context())
	if u.DisplayName != "" {
		return u.DisplayName
	}
	return u.Email
}

// relayDisplayHost 从 relay 注册端点集取 sdata 端点的域名（面板展示用；
// 未宣告 sdata 或域名为空返回 ""，web 回落显示连接用的裸 IP）。
func relayDisplayHost(eps []proto.EndpointDesc) string {
	for _, e := range eps {
		if e.Transport == "sdata" && e.Host != "" {
			return e.Host
		}
	}
	return ""
}

// relayHostLeg 从候选里取 host 腿地址（transport=quic）。
func relayHostLeg(eps []proto.EndpointDesc) string {
	for _, e := range eps {
		if e.Transport == "quic" && e.Host != "" {
			return net.JoinHostPort(e.Host, strconv.Itoa(e.Port))
		}
	}
	return ""
}

// candidateCertSHA 取 relay 注册端点里 wt 候选携带的自签证书指纹（host 腿
// 与 wt 腿共用同一证书，指纹一致）。空 = relay 用域名+CA 证书（host 走
// 系统 Web PKI 校验，无需钉扎）。
func candidateCertSHA(eps []proto.EndpointDesc) string {
	for _, e := range eps {
		if e.Transport == "wt" && e.CertSHA256 != "" {
			return e.CertSHA256
		}
	}
	return ""
}

// orderCandidates 排序：wt 优先、ws 次之、quic（host 腿，viewer 不可用）
// 不进候选。
func orderCandidates(eps []proto.EndpointDesc) []proto.EndpointDesc {
	out := make([]proto.EndpointDesc, 0, len(eps))
	for _, e := range eps {
		if e.Transport == "wt" {
			out = append(out, e)
		}
	}
	for _, e := range eps {
		if e.Transport == "ws" {
			out = append(out, e)
		}
	}
	return out
}

// candidateHostPort 取指定传输候选的 host:port（无 = 空串）。
func candidateHostPort(eps []proto.EndpointDesc, transport string) string {
	for _, e := range eps {
		if e.Transport == transport && e.Host != "" && e.Port > 0 {
			return net.JoinHostPort(e.Host, strconv.Itoa(e.Port))
		}
	}
	return ""
}

// hostOnly 剥离 Host 头的 :port 部分（空 = 形态异常，调用方保底原样）。
func hostOnly(host string) string {
	if h, _, err := net.SplitHostPort(host); err == nil {
		return h
	}
	return host
}

// rtvStats 中继观测面（登录态可访问；按角色分级返回）：
//   - admin：完整快照（内嵌 hub 的 hosts/uptimeSec + 外置 relay pool 全量字段）；
//   - 非 admin：仅脱敏聚合摘要（绝不返回 hosts 节点 ID 或内部 clockDriftMs/
//     loadScore/liveSessions/lastBeat 字段）。
func (h *handlers) rtvStats(w http.ResponseWriter, r *http.Request) {
	u := auth.UserFrom(r.Context())
	if !u.IsAdmin {
		out := map[string]any{"enabled": h.rtv != nil}
		if h.rtv != nil {
			if up, ok := h.rtv.Hub.Snapshot()["uptimeSec"]; ok {
				out["uptimeSec"] = up
			}
		}
		if h.pool != nil {
			raw := h.pool.Snapshot()
			relays := make([]map[string]any, 0, len(raw))
			for _, item := range raw {
				relays = append(relays, map[string]any{
					"id":         item["id"],
					"region":     item["region"],
					"status":     item["status"],
					"online":     item["online"],
					"probeFails": item["probeFails"],
					"stats":      item["stats"],
				})
			}
			out["relays"] = relays
		}
		respondJSON(w, http.StatusOK, out)
		return
	}
	if h.rtv == nil {
		out := map[string]any{"enabled": false}
		if h.pool != nil {
			out["relays"] = h.pool.Snapshot()
		}
		respondJSON(w, http.StatusOK, out)
		return
	}
	snap := h.rtv.Hub.Snapshot()
	snap["relayId"] = rtv.EmbeddedRelayID
	if h.pool != nil {
		snap["relays"] = h.pool.Snapshot()
	}
	respondJSON(w, http.StatusOK, snap)
}
