// http.go — relay HTTP 腿（/ws 兜底、会话数据腿、/healthz、/metrics）。
package main

import (
	"crypto/tls"
	"fmt"
	"net"
	"net/http"
	"time"

	"xnc/rtv"
)

// startHTTPLeg 同步绑定监听端口并返回 *http.Server，端口冲突等启动错误立即暴露，
// 避免在端口未就绪时仍向主站宣告 ws/sdata 端点。
func startHTTPLeg(addr, certFile, keyFile string, srv *rtv.Server, sessRouter *sessionRouter, certs *certManager) (*http.Server, error) {
	mux := http.NewServeMux()
	mux.HandleFunc("/ws", srv.WSHandler())
	mux.HandleFunc("/api/agent/session", sessRouter.AgentLegHandler())
	mux.HandleFunc("/api/session/{sid}", sessRouter.ClientLegHandler())
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	})
	mux.HandleFunc("/metrics", func(w http.ResponseWriter, _ *http.Request) {
		st := srv.Hub.Stats()
		dataSess := 0
		if sessRouter != nil {
			dataSess = len(sessRouter.ActiveSids())
		}
		certLeftSec := 0.0
		if certs != nil {
			certLeftSec = certs.expiresIn().Seconds()
		}
		w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
		fmt.Fprintf(w, "# HELP xnc_relay_hosts_connected Active desktop host QUIC connections.\n"+
			"# TYPE xnc_relay_hosts_connected gauge\nxnc_relay_hosts_connected %d\n"+
			"# HELP xnc_relay_viewers_connected Active desktop viewers.\n"+
			"# TYPE xnc_relay_viewers_connected gauge\nxnc_relay_viewers_connected %d\n"+
			"# HELP xnc_relay_data_sessions_active Active session-data WS sessions.\n"+
			"# TYPE xnc_relay_data_sessions_active gauge\nxnc_relay_data_sessions_active %d\n"+
			"# HELP xnc_relay_cert_expiry_seconds Seconds remaining before WT self-signed cert expires.\n"+
			"# TYPE xnc_relay_cert_expiry_seconds gauge\nxnc_relay_cert_expiry_seconds %.0f\n",
			st.Hosts, st.Viewers, dataSess, certLeftSec)
	})

	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, fmt.Errorf("http leg listen %s: %w", addr, err)
	}
	srvHTTP := &http.Server{Addr: addr, Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	if certFile != "" && keyFile != "" {
		cert, err := tls.LoadX509KeyPair(certFile, keyFile)
		if err != nil {
			_ = ln.Close()
			return nil, fmt.Errorf("http leg load tls keypair: %w", err)
		}
		ln = tls.NewListener(ln, &tls.Config{
			Certificates: []tls.Certificate{cert},
			MinVersion:   tls.VersionTLS12,
		})
		log.Info("http leg (tls)", "addr", addr)
	} else {
		log.Info("http leg (plain; front with caddy for browser TLS)", "addr", addr)
	}
	go func() {
		if err := srvHTTP.Serve(ln); err != nil && err != http.ErrServerClosed {
			log.Error("http leg failed", "err", err)
		}
	}()
	return srvHTTP, nil
}
