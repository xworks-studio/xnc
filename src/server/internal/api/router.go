package api

import (
	"context"
	"crypto/tls"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"

	"xnc/proto"
	"xnc/rtv"
	"xnc/server"
	"xnc/server/internal/auth"
	"xnc/server/internal/config"
	"xnc/server/internal/db"
	"xnc/server/internal/ratelimit"
	"xnc/server/internal/registry"
	"xnc/server/internal/rtvpool"
	"xnc/server/internal/session"
	"xnc/server/internal/version"
)

type handlers struct {
	st   *db.Store
	cfg  config.Config
	reg  *registry.Registry
	sess *session.Manager
	rtv  *rtv.Server // RTV 中继（desktop 媒体面；XNC_RTV_ENDPOINT 未配置时腿仍监听但会话 503）
	// rtvSign RelayTicket 签发器（relay-plane spec §3.1：host 张按
	// (node,relay) 等值复用、viewer 张按会话铸造；私钥绝不外流）。
	rtvSign *rtv.Signer
	// pool relay 池管理器（nil 仅出现在未完成装配的测试构造里）。
	pool *rtvpool.Manager
	// SAS 回执关联表（2026-09-17 安全桌面交互）：reqId → 等待中的
	// POST /desktop/sas handler。agentws 的 SAS_RESULT 分发投递；超时由
	// 等待方自清（sasAckTimeout），迟到的回执静默落空。
	sasMu      sync.Mutex
	sasWaiters map[string]chan proto.SasResult

	// 入口防爆破限流器（仅 cfg.RateLimitEnabled=true 时非 nil；nil 恒放行）。
	loginIPLimit    *ratelimit.Limiter
	loginEmailLimit *ratelimit.Limiter
	enrollIPLimit   *ratelimit.Limiter
}

// Close 停止 handler 的后台 worker（内嵌 RTV 监听腿等）。
// 生产经 NewApp().Close() 在 cmd/xnc-server/main.go 优雅停机时调用。
func (h *handlers) Close() error {
	if h.rtv != nil {
		return h.rtv.Close(context.Background())
	}
	return nil
}

// defaultJSONBodyLimit 为普通 JSON API 设置 64 KiB 请求体上限，防止无界缓冲。
const defaultJSONBodyLimit = 64 << 10

func maxBodyMiddleware(limit int64) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Body != nil && r.Method != http.MethodGet && r.Method != http.MethodHead {
				r.Body = http.MaxBytesReader(w, r.Body, limit)
			}
			next.ServeHTTP(w, r)
		})
	}
}

// App 生产入口的应用句柄：内嵌 http.Handler（router），并携带停止后台 worker
// （relay 池健康探测）的 Close。main.go 停机时先调用 Close（停探测 goroutine）
// 再排空 HTTP 连接。
type App struct {
	http.Handler
	close func()
}

// Close 停止后台 worker（幂等；未启动 worker 时 no-op）。
func (a *App) Close() error {
	if a.close != nil {
		a.close()
	}
	return nil
}

// NewApp 生产入口：与 NewRouter（sess=nil 自建）等价，但返回 *App 携带 Close，
// 优雅停机时先停 relay 池探测 goroutine 再等 HTTP 排空。
func NewApp(st *db.Store, cfg config.Config, reg *registry.Registry) *App {
	r, closeFn := newRouterWithSession(st, cfg, reg, nil)
	return &App{Handler: r, close: closeFn}
}

func NewRouter(st *db.Store, cfg config.Config, reg *registry.Registry) http.Handler {
	return NewRouterWithSession(st, cfg, reg, nil)
}

// NewRouterWithSession 允许注入共享的 session manager（测试经 TestEnv.Sess 直接
// 驱动会话生命周期）；sess 为 nil 时自建并按 config 覆写 shell 治理参数
// （NewRouter/NewApp 即此生产路径；Manager.New 的默认值仅零值兜底）。
func NewRouterWithSession(st *db.Store, cfg config.Config, reg *registry.Registry, sess *session.Manager) http.Handler {
	r, _ := newRouterWithSession(st, cfg, reg, sess)
	return r
}

// newRouterWithSession 共享构造：返回 router 与停止后台 worker 的闭包（生产经
// NewApp().Close() 调用；测试直接经 manager.Stop() 治理）。
func newRouterWithSession(st *db.Store, cfg config.Config, reg *registry.Registry, sess *session.Manager) (http.Handler, func()) {
	ownsSess := sess == nil
	if sess == nil {
		sess = session.New(reg, slog.Default())
		sess.ShellPerNode = cfg.ShellPerNode
		sess.ShellIdleTimeout = cfg.ShellIdleTimeout
		sess.ShellMaxLifetime = cfg.ShellMaxLifetime
		sess.CuPerNode = cfg.CuPerNode
		sess.DesktopPerNode = cfg.DesktopPerNode
		sess.DesktopIdleTimeout = cfg.DesktopIdleTimeout
	}
	h := &handlers{st: st, cfg: cfg, reg: reg, sess: sess}
	if cfg.RateLimitEnabled {
		h.loginIPLimit = ratelimit.New(20, time.Minute)
		h.loginEmailLimit = ratelimit.New(10, time.Minute)
		h.enrollIPLimit = ratelimit.New(30, time.Minute)
	}
	// RTV 票据签发/验签（relay-plane spec §3.1/§3.4）：签名密钥 env 注入
	// （部署持久）；缺省进程内生成并告警（重启作废——relay-0 会话本就随进程
	// 消亡，可接受；部署外部 relay 前必须配置 XNC_RTV_SIGNING_KEY）。
	// 签发/验签与内嵌无关（relay-only 形态也要给外置 relay 出票），恒装配。
	var rtvSign *rtv.Signer
	if hexKey := cfg.RTVSigningKey; hexKey != "" {
		s, err := rtv.NewSignerFromHex(hexKey)
		if err != nil {
			slog.Error("rtv: bad XNC_RTV_SIGNING_KEY, falling back to ephemeral key", "err", err)
		} else {
			rtvSign = s
		}
	}
	if rtvSign == nil {
		priv, err := rtv.GenerateSigningKey()
		if err != nil {
			slog.Error("rtv: signing keygen failed", "err", err)
		} else {
			rtvSign = rtv.NewSignerFromKey(priv)
		}
		slog.Warn("rtv: using EPHEMERAL ticket signing key (no XNC_RTV_SIGNING_KEY); tickets die with process restart")
	}
	h.rtvSign = rtvSign

	// 内嵌 RTV（relay-0）装配：仅 XNC_RTV_EMBEDDED=true（dev 单机全内嵌）。
	// 默认 false（2026-09-11 主站缩减决策）：主站不创建媒体面、不挂 /ws、
	// 不启 ACME——桌面只经外置 relay（无可用 → 503 RTV_NO_RELAY）。
	if cfg.RTVEmbedded {
		var tlsProv func([]string) *tls.Config
		switch {
		case cfg.RTVACMEDomain != "":
			certFile, keyFile, err := rtv.StartACME(rtv.ACMEConfig{
				Dir: cfg.RTVACMEDir, Domain: cfg.RTVACMEDomain, Email: cfg.RTVACMEEmail,
				AlidnsKey: cfg.AlidnsKey, AlidnsSecret: cfg.AlidnsSecret,
				Staging: cfg.RTVACMEStaging,
			})
			if err != nil {
				slog.Error("rtv: acme failed, falling back to dev self-signed (WT legs will be browser-unusable; WS fallback rides caddy)", "err", err)
				tlsProv = rtv.DevSelfSigned()
			} else {
				tlsProv = rtv.CertFiles(certFile, keyFile)
			}
		case cfg.RTVCertFile != "" && cfg.RTVKeyFile != "":
			tlsProv = rtv.CertFiles(cfg.RTVCertFile, cfg.RTVKeyFile)
		default:
			tlsProv = rtv.DevSelfSigned()
		}
		verifier, err := rtv.NewVerifier([]string{rtvSign.PublicKeyHex()})
		if err != nil {
			slog.Error("rtv: verifier init failed", "err", err)
		}
		rtvHost := &rtv.SimpleHost{Verifier: verifier,
			TouchFn: sess.TouchActivity, // viewer 控制帧 → janitor idle/lease 判据
			EventFn: func(typ, node, session string) {
				slog.Info("rtv event", "typ", typ, "node", node, "session", session)
			}}
		h.rtv = rtv.New(rtv.Options{HostAddr: cfg.RTVHostAddr, WTAddr: cfg.RTVWTAddr},
			tlsProv, rtvHost, cfg.RTVWSOrigins)
		if err := h.rtv.Start(); err != nil {
			slog.Error("rtv legs failed to start", "err", err)
		}
	} else {
		slog.Info("rtv: embedded relay disabled (XNC_RTV_EMBEDDED=false); desktop sessions require external relays")
		if cfg.RTVStreamEndpoint != "" {
			slog.Warn("rtv: XNC_RTV_ENDPOINT ignored (embedded relay disabled; relay-only mode assigns relay host legs)")
		}
	}
	// relay 池管理器（外部中继）。控制连接挂公开路由（身份 = 注册公钥的
	// 挑战-应答）；健康探测随 router 生命周期。relay-only 形态这是唯一
	// 媒体路径的来源。
	h.pool = rtvpool.New(st, cfg, slog.Default(), rtvSign.PublicKeyHex(), sess.TouchActivity, sess.NotifyClose)
	h.pool.Start()
	r := chi.NewRouter()

	r.Get("/api/health", func(w http.ResponseWriter, _ *http.Request) {
		respondJSON(w, http.StatusOK, map[string]string{"status": "ok", "version": version.Version})
	})
	// Prometheus 指标面（文本 0.0.4；无外部依赖）。
	r.Get("/metrics", h.prometheusMetrics)

	r.Route("/api/auth", func(ar chi.Router) {
		ar.Use(maxBodyMiddleware(defaultJSONBodyLimit))
		ar.Post("/login", h.login)
		ar.Group(func(g chi.Router) {
			g.Use(auth.Middleware(cfg.JWTSecret, st))
			g.Get("/me", h.me)
			g.Patch("/me", h.updateMe)
			g.Post("/password", h.changePassword)
			g.Post("/revoke-sessions", h.revokeOwnSessions)
		})
	})

	r.Route("/api/clusters", func(cr chi.Router) {
		cr.Use(auth.Middleware(cfg.JWTSecret, st))
		cr.Use(maxBodyMiddleware(defaultJSONBodyLimit))
		cr.Get("/", h.listClusters)
		cr.Post("/", h.createCluster)
		// 详情：任一成员（非成员 404）；改名：owner-only
		cr.Get("/{id}", h.getCluster)
		cr.Patch("/{id}", h.renameCluster)
		// 软删除：owner-only，有节点 409（handler 内判定）
		cr.Delete("/{id}", h.deleteCluster)
		// 用户 JWT 授权的节点注册（spec §6.4）：任一成员；409 含冲突 cluster 名
		cr.Post("/{id}/nodes/register", h.userRegisterNode)
	})

	// 用户管理：无自注册，仅平台 admin（auth.RequireAdmin 统一强制）。
	r.Route("/api/users", func(ur chi.Router) {
		ur.Use(auth.Middleware(cfg.JWTSecret, st))
		ur.Use(auth.RequireAdmin)
		ur.Use(maxBodyMiddleware(defaultJSONBodyLimit))
		ur.Post("/", h.createUser)
		ur.Get("/", h.listUsers)
		ur.Patch("/{id}", h.updateUser)
		ur.Delete("/{id}", h.deleteUser)
		ur.Post("/{id}/revoke-sessions", h.adminRevokeUserSessions)
	})

	// RTV 中继观测面（admin-only：含拓扑与活跃会话 ID）。
	r.Route("/api/rtv", func(tr chi.Router) {
		tr.Use(auth.Middleware(cfg.JWTSecret, st))
		tr.Use(auth.RequireAdmin)
		tr.Get("/stats", h.rtvStats)
	})

	// 审计查询：admin-only，可选过滤 + 分页。
	r.Route("/api/audit", func(ar chi.Router) {
		ar.Use(auth.Middleware(cfg.JWTSecret, st))
		ar.Use(auth.RequireAdmin)
		ar.Get("/", h.listAudit)
	})

	r.Route("/api/clusters/{id}/enrollment-tokens", func(tr chi.Router) {
		tr.Use(auth.Middleware(cfg.JWTSecret, st))
		tr.Use(maxBodyMiddleware(defaultJSONBodyLimit))
		tr.Post("/", h.createEnrollToken)
	})
	// membership 管理：列表任一成员可用；增删/改角色仅 owner（handler 内判定）。
	r.Route("/api/clusters/{id}/members", func(mr chi.Router) {
		mr.Use(auth.Middleware(cfg.JWTSecret, st))
		mr.Use(maxBodyMiddleware(defaultJSONBodyLimit))
		mr.Get("/", h.listMembers)
		mr.Post("/", h.addMember)
		mr.Patch("/{userId}", h.updateMemberRole)
		mr.Delete("/{userId}", h.removeMember)
	})
	r.With(maxBodyMiddleware(defaultJSONBodyLimit)).Post("/api/agent/enroll", h.agentEnroll)
	r.Get("/api/agent/connect", h.agentConnect)
	// 会话 WS（两侧均 token 即凭证，不走 JWT）
	r.Get("/api/session/{id}", h.clientSessionWS)
	r.Get("/api/agent/session", h.agentSessionWS)
	// RTV WS 兜底腿（token 即凭证；经 caddy TCP443 → 主 mux）——仅内嵌
	// 模式挂载（relay-only 的 WS 兜底在 relay 主机的 HTTP mux 上）。
	if h.rtv != nil {
		r.Get("/ws", h.rtv.WSHandler())
	}
	// relay 控制连接（公开：身份凭据 = 注册公钥挑战-应答，无 JWT）
	r.Get("/api/relay/connect", h.pool.Handler())

	// 自更新管理面（admin-only 统一由 RequireAdmin 中间件把关）。
	r.Route("/api/admin", func(ar chi.Router) {
		ar.Use(auth.Middleware(cfg.JWTSecret, st))
		ar.Use(auth.RequireAdmin)
		ar.Post("/releases", h.adminUploadRelease) // 保留 128 MiB multipart 上限
		ar.Get("/releases", h.adminListReleases)
		ar.Delete("/releases/{id}", h.adminDeleteRelease)
		ar.With(maxBodyMiddleware(defaultJSONBodyLimit)).Post("/rollout", h.adminRollout)
		ar.Get("/relays", h.adminListRelays)
		ar.With(maxBodyMiddleware(defaultJSONBodyLimit)).Patch("/relays/{id}", h.adminSetRelayStatus)
		ar.Get("/sessions", h.adminListSessions)
		ar.Delete("/sessions/{id}", h.adminKillSession)
	})
	// CLI 自更新（用户 JWT）：元信息 + 二进制
	r.Route("/api/cli", func(cr chi.Router) {
		cr.Use(auth.Middleware(cfg.JWTSecret, st))
		cr.Get("/latest", h.cliLatest)
		cr.Get("/download", h.cliDownload)
	})

	// 安装器分发（设计 §4，无认证——产品首次下载入口）：/installer 直流
	// 频道最新安装器（release 内制品名 setup.exe）+ /installer.json 动态版本
	// 清单（xnc upgrade --check / CI 消费；历史端点名 /setup.exe /setup.json
	// 已换轨）。安装器是唯一安装入口：历史的一行流（/a/* /c* /install/*.ps1）
	// 已在上线前整体移除。
	r.Get("/installer", h.setupDownload)
	r.Head("/installer", h.setupDownload)
	r.Get("/installer.json", h.setupManifest)
	r.Head("/installer.json", h.setupManifest)
	// Linux 一键安装引导（curl -L /install.sh | sudo bash；平台化分发）。
	r.Get("/install.sh", h.installScript)
	r.Head("/install.sh", h.installScript)

	r.Route("/api/nodes", func(nr chi.Router) {
		nr.Use(auth.Middleware(cfg.JWTSecret, st))
		nr.Get("/", h.listNodes)
		nr.Get("/{id}", h.getNode)
		// 节点改名（0006 后管理弹窗）：owner-only，cluster 内重名 409
		nr.With(maxBodyMiddleware(defaultJSONBodyLimit)).Patch("/{id}", h.renameNode)
		// exec：鉴权 + membership 通过后创建会话并下发 SESSION_OPEN，202 异步语义（自行执行 512KB 上限）
		nr.Post("/{id}/exec", h.execStart)
		// shell：同一会话创建路径（startSession），kind=shell，ConPTY 交互式终端
		nr.With(maxBodyMiddleware(defaultJSONBodyLimit)).Post("/{id}/shell", h.shellStart)
		// file：上传（path+size+sha256）/下载（path）会话，kind=file，startSession 路径
		nr.With(maxBodyMiddleware(defaultJSONBodyLimit)).Post("/{id}/files/upload", h.fileUpload)
		nr.With(maxBodyMiddleware(defaultJSONBodyLimit)).Post("/{id}/files/download", h.fileDownload)
		// tunnel：RDP 等端口隧道，kind=tunnel，白名单 target 解析 host/port
		nr.With(maxBodyMiddleware(defaultJSONBodyLimit)).Post("/{id}/tunnel", h.tunnelStart)
		// computer-use（2026-11-13 原生设计）：UIA 语义面会话
		nr.With(maxBodyMiddleware(defaultJSONBodyLimit)).Post("/{id}/computer-use", h.cuStart)
		// desktop：实时桌面会话（RTV 中继）
		nr.With(maxBodyMiddleware(defaultJSONBodyLimit)).Post("/{id}/desktop", h.desktopStart)
		// SAS：web 工具栏"发送 Ctrl+Alt+Del"
		nr.With(maxBodyMiddleware(defaultJSONBodyLimit)).Post("/{id}/desktop/sas", h.nodeSas)
		// 管理动作：owner-only（handler 内经 requireMinRoleIgnoreDisabled 判定）
		nr.With(maxBodyMiddleware(defaultJSONBodyLimit)).Post("/{id}/disable", h.nodeDisable)
		nr.With(maxBodyMiddleware(defaultJSONBodyLimit)).Post("/{id}/enable", h.nodeEnable)
		// 跨 cluster 搬迁（0005）：源 ∧ 目标 cluster 双 owner
		nr.With(maxBodyMiddleware(defaultJSONBodyLimit)).Post("/{id}/move", h.moveNode)
		// 硬删除节点：节点所属 cluster 的 owner 或平台 admin
		nr.Delete("/{id}", h.deleteNode)
	})

	// 内嵌 Web UI 兜底（Phase 7）：作为最后一条注册，chi 静态路由
	// （/api/*）优先命中，其余路径走 SPA——静态文件直出，未命中回落
	// index.html（react-router 客户端路由）；/api/* 前缀在 handler 内
	// 保持 404，不被 SPA 吞掉。
	r.Mount("/", server.SPAHandler())
	return r, func() {
		h.pool.Stop()
		if ownsSess {
			sess.Close()
		}
		_ = h.Close()
	}
}
