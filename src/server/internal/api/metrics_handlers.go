package api

import (
	"fmt"
	"net/http"
	"strings"

	"xnc/proto"
	"xnc/server/internal/version"
)

// prometheusMetrics 处理 GET /metrics：零外部依赖输出标准 Prometheus 0.0.4
// 文本指标面（构建版本、在线节点数、按 kind 分布的活跃会话数、外置 relay 池
// 健康/带宽/时钟漂移）。供内网/本机监控抓取或通过反代做访问控制。
func (h *handlers) prometheusMetrics(w http.ResponseWriter, _ *http.Request) {
	var b strings.Builder
	fmt.Fprintf(&b, "# HELP xnc_build_info XNC server build version.\n")
	fmt.Fprintf(&b, "# TYPE xnc_build_info gauge\n")
	fmt.Fprintf(&b, "xnc_build_info{version=%q} 1\n", version.Version)

	onlineNodes := 0
	if h.reg != nil {
		onlineNodes = h.reg.Count()
	}
	fmt.Fprintf(&b, "# HELP xnc_nodes_online Number of nodes with active control connections.\n")
	fmt.Fprintf(&b, "# TYPE xnc_nodes_online gauge\n")
	fmt.Fprintf(&b, "xnc_nodes_online %d\n", onlineNodes)

	fmt.Fprintf(&b, "# HELP xnc_sessions_active Active sessions by kind.\n")
	fmt.Fprintf(&b, "# TYPE xnc_sessions_active gauge\n")
	kinds := []string{
		proto.KindExec, proto.KindShell, proto.KindFile,
		proto.KindTunnel, proto.KindDesktop, proto.KindComputerUse,
	}
	for _, k := range kinds {
		n := 0
		if h.sess != nil {
			n = h.sess.CountActive(k)
		}
		fmt.Fprintf(&b, "xnc_sessions_active{kind=%q} %d\n", k, n)
	}

	var relays []map[string]any
	if h.pool != nil {
		relays = h.pool.Snapshot()
	}
	fmt.Fprintf(&b, "# HELP xnc_relays_online Number of connected external relays.\n")
	fmt.Fprintf(&b, "# TYPE xnc_relays_online gauge\n")
	fmt.Fprintf(&b, "xnc_relays_online %d\n", len(relays))

	if len(relays) > 0 {
		// 按指标族分组输出，符合 Prometheus 0.0.4 规范（不得在样本间交错不同指标族）。
		labels := make([]string, len(relays))
		for i, r := range relays {
			id, _ := r["id"].(string)
			region, _ := r["region"].(string)
			status, _ := r["status"].(string)
			labels[i] = fmt.Sprintf("relay=%q,region=%q,status=%q", id, region, status)
		}
		fmt.Fprintf(&b, "# HELP xnc_relay_sessions Active desktop host sessions per relay.\n")
		fmt.Fprintf(&b, "# TYPE xnc_relay_sessions gauge\n")
		for i, r := range relays {
			if st, ok := r["stats"].(proto.RelayStats); ok {
				fmt.Fprintf(&b, "xnc_relay_sessions{%s} %d\n", labels[i], st.Sessions)
			}
		}
		fmt.Fprintf(&b, "# HELP xnc_relay_viewers Active viewers per relay.\n")
		fmt.Fprintf(&b, "# TYPE xnc_relay_viewers gauge\n")
		for i, r := range relays {
			if st, ok := r["stats"].(proto.RelayStats); ok {
				fmt.Fprintf(&b, "xnc_relay_viewers{%s} %d\n", labels[i], st.Viewers)
			}
		}
		fmt.Fprintf(&b, "# HELP xnc_relay_mbps_out Outbound media bandwidth Mbps per relay.\n")
		fmt.Fprintf(&b, "# TYPE xnc_relay_mbps_out gauge\n")
		for i, r := range relays {
			if st, ok := r["stats"].(proto.RelayStats); ok {
				fmt.Fprintf(&b, "xnc_relay_mbps_out{%s} %.3f\n", labels[i], st.MbpsOut)
			}
		}
		fmt.Fprintf(&b, "# HELP xnc_relay_probe_fails Consecutive host-leg probe failures per relay.\n")
		fmt.Fprintf(&b, "# TYPE xnc_relay_probe_fails gauge\n")
		for i, r := range relays {
			if pf, ok := r["probeFails"].(int); ok {
				fmt.Fprintf(&b, "xnc_relay_probe_fails{%s} %d\n", labels[i], pf)
			}
		}
		fmt.Fprintf(&b, "# HELP xnc_relay_clock_drift_ms Observed clock drift in milliseconds per relay.\n")
		fmt.Fprintf(&b, "# TYPE xnc_relay_clock_drift_ms gauge\n")
		for i, r := range relays {
			if cd, ok := r["clockDriftMs"].(int64); ok {
				fmt.Fprintf(&b, "xnc_relay_clock_drift_ms{%s} %d\n", labels[i], cd)
			}
		}
	}

	w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(b.String()))
}
