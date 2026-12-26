// xnc-relay — RTV 外部中继（relay-plane，spec 2026-09-08 §4.2）。
// 组装 xnc/rtv host QUIC + viewer WT 两腿 + HTTP 腿（/ws + 会话数据腿 + /healthz + /metrics）。
package main

import (
	"context"
	"crypto/ed25519"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"xnc/rtv"
)

var log = slog.New(slog.NewJSONHandler(os.Stdout, nil))

func main() {
	var (
		serverURL   = flag.String("server", "", "控制连接地址（wss://xnc.app/api/relay/connect，经 caddy TCP443）")
		dataDir     = flag.String("data-dir", "/var/lib/xnc-relay", "状态目录（identity/relay id，0600）")
		publicHost  = flag.String("public-host", "", "注册端点的对外地址（纯 IP，如 47.96.83.132）")
		hostAddr    = flag.String("host-addr", ":4433", "host 腿 QUIC 监听地址")
		wtAddr      = flag.String("wt-addr", ":443", "viewer WT 腿监听地址")
		hostPort    = flag.Int("host-port", 4433, "注册端点：host 腿对外端口")
		wtPort      = flag.Int("wt-port", 443, "注册端点：WT 腿对外端口")
		region      = flag.String("region", "", "区域标签（分配打分的区域权重）")
		allowOrigin = flag.String("allow-origin", "", "WT/WS 腿放行的页面 Origin（逗号分隔，如 https://xnc.app）")
		maxSessions = flag.Int("max-sessions", 100, "容量声明：并发会话上限（打分用）")
		maxMbpsOut  = flag.Int("max-mbps-out", 500, "容量声明：出带宽上限 Mbps")
		httpAddr    = flag.String("http-addr", "127.0.0.1:8080", "HTTP 腿监听地址（/ws + /healthz + 会话数据腿；空 = 关闭）")
		wsPort      = flag.Int("ws-port", 443, "注册端点：WS 兜底腿对外端口（caddy 前置 = 443）")
		httpCert    = flag.String("http-cert", "", "HTTP 腿直启 TLS 证书（PEM；空 = 明文，由 caddy 前置终结 TLS）")
		httpKey     = flag.String("http-key", "", "HTTP 腿直启 TLS 私钥（PEM）")
		sessionHost = flag.String("session-host", "", "会话数据腿对外域名（如 r1.xnc.app；空 = 不宣告会话数据面）")
		sessionPort = flag.Int("session-port", 443, "注册端点：会话数据腿对外端口（caddy 前置 = 443）")
	)
	flag.Parse()
	if *serverURL == "" || *publicHost == "" {
		fmt.Fprintln(os.Stderr, "xnc-relay: --server and --public-host are required")
		os.Exit(2)
	}
	if err := os.MkdirAll(*dataDir, 0o700); err != nil {
		log.Error("data dir", "err", err)
		os.Exit(1)
	}

	priv := loadOrCreateIdentity(*dataDir)
	pubHex := hex.EncodeToString(priv.Public().(ed25519.PublicKey))
	relayID := loadRelayID(*dataDir)

	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()

	certs, err := newCertManager(ctx, *dataDir)
	if err != nil {
		log.Error("wt cert init", "err", err)
		os.Exit(1)
	}
	tlsProv := certs.provider()

	verifier, err := rtv.NewVerifier(nil)
	if err != nil {
		log.Error("verifier", "err", err)
		os.Exit(1)
	}
	host := &rtv.SimpleHost{Verifier: verifier}

	var allowOrigins []string
	for _, o := range strings.Split(*allowOrigin, ",") {
		if o = strings.TrimSpace(o); o != "" {
			allowOrigins = append(allowOrigins, o)
		}
	}
	srv := rtv.New(rtv.Options{
		HostAddr:       *hostAddr,
		WTAddr:         *wtAddr,
		RelayID:        relayID,
		WTAllowOrigins: allowOrigins,
	}, tlsProv, host, allowOrigins)
	if err := srv.Start(); err != nil {
		log.Error("legs start", "err", err)
		os.Exit(1)
	}

	sessRouter := newSessionRouter(verifier, srv.RelayID, allowOrigins)
	epCfg := endpointConfig{
		publicHost: *publicHost, wtPort: *wtPort, hostPort: *hostPort,
		wsPort: *wsPort, sessionHost: *sessionHost, sessionPort: *sessionPort,
		httpLeg: *httpAddr != "", certSHA: certs.SHA,
	}

	var srvHTTP *http.Server
	if *httpAddr != "" {
		srvHTTP, err = startHTTPLeg(*httpAddr, *httpCert, *httpKey, srv, sessRouter, certs)
		if err != nil {
			log.Error("http leg start", "err", err)
			_ = srv.Close(context.Background())
			os.Exit(1)
		}
	}

	go controlLoop(ctx, *serverURL, pubHex, priv, epCfg.build,
		*region, *maxSessions, *maxMbpsOut, srv, verifier, *dataDir, sessRouter, certs.Changed)

	<-ctx.Done()
	log.Info("xnc-relay shutting down")
	shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer shutdownCancel()
	if srvHTTP != nil {
		if err := srvHTTP.Shutdown(shutdownCtx); err != nil {
			log.Warn("http leg shutdown", "err", err)
		}
	}
	if err := srv.Close(shutdownCtx); err != nil {
		log.Warn("rtv server shutdown", "err", err)
	}
}

func mustJSON(v any) json.RawMessage {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return b
}
