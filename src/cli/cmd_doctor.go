// cmd_doctor.go — `xnc doctor`：一键诊断 CLI 版本、控制面连通性、时钟偏差、
// 认证会话、代理环境变量与本机 agent 服务状态，支持表格/清单与 --json 输出。
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"
)

const (
	doctorStatusOK   = "ok"
	doctorStatusWarn = "warn"
	doctorStatusFail = "fail"

	doctorClockWarnThreshold = 60 * time.Second
	doctorClockFailThreshold = 300 * time.Second
)

// doctorNow 为时钟偏差检查提供可注入的当前时间（测试覆盖用）。
var doctorNow = time.Now

type doctorCheck struct {
	Name   string `json:"name"`
	Status string `json:"status"` // "ok" | "warn" | "fail"
	Detail string `json:"detail"`
	Hint   string `json:"hint,omitempty"`
}

type doctorReport struct {
	Healthy bool          `json:"healthy"`
	Server  string        `json:"server"`
	Version string        `json:"version"`
	Checks  []doctorCheck `json:"checks"`
}

func newDoctorCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "doctor",
		Short: "Diagnose CLI, server connectivity, clock skew, auth, proxy, and local agent",
		Long: `Run a suite of diagnostic checks to verify XNC CLI and environment health:
  - cli_version:   CLI build version and resolved control plane URL
  - server_health: /api/health reachability, latency, and server version
  - clock_skew:    local UTC clock vs server HTTP Date header
  - auth_session:  token presence and /api/auth/me validation
  - proxy_env:     HTTP_PROXY / HTTPS_PROXY / ALL_PROXY detection
  - local_agent:   local agentctl service/registration state`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runDoctor(cmd)
		},
	}
	addJSONFlag(cmd)
	return cmd
}

func runDoctor(cmd *cobra.Command) error {
	cfg, _ := LoadConfig()
	server := resolveServer(cmd, cfg)
	token := resolveToken(cmd, cfg)

	checks := make([]doctorCheck, 0, 6)

	// 1. cli_version
	checks = append(checks, doctorCheck{
		Name:   "cli_version",
		Status: doctorStatusOK,
		Detail: fmt.Sprintf("xnc %s (server: %s)", cliVersion, server),
	})

	// 2. server_health + 捕获 HTTP Date 头供 clock_skew 使用
	healthCheck, dateHeader, healthOK := checkServerHealth(cmd.Context(), server)
	checks = append(checks, healthCheck)

	// 3. clock_skew
	checks = append(checks, checkClockSkew(healthOK, dateHeader))

	// 4. auth_session
	checks = append(checks, checkAuthSession(server, token))

	// 5. proxy_env
	checks = append(checks, checkProxyEnv())

	// 6. local_agent
	checks = append(checks, checkLocalAgent(cmd.Context()))

	healthy := true
	for _, c := range checks {
		if c.Status == doctorStatusFail {
			healthy = false
			break
		}
	}

	report := doctorReport{
		Healthy: healthy,
		Server:  server,
		Version: cliVersion,
		Checks:  checks,
	}

	if jsonOut(cmd) {
		PrintJSON(healthy, report, nil)
	} else {
		printDoctorReport(report)
	}

	if !healthy {
		return &exitError{code: 1, msg: "doctor found failing checks"}
	}
	return nil
}

func checkServerHealth(ctx context.Context, server string) (doctorCheck, string, bool) {
	base := strings.TrimRight(server, "/")
	hc := &http.Client{Timeout: 10 * time.Second}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/api/health", nil)
	if err != nil {
		return doctorCheck{
			Name:   "server_health",
			Status: doctorStatusFail,
			Detail: err.Error(),
			Hint:   "check the configured server URL",
		}, "", false
	}
	req.Header.Set("User-Agent", "xnc-cli/"+cliVersion)

	start := time.Now()
	resp, err := hc.Do(req)
	latencyMs := time.Since(start).Milliseconds()
	if err != nil {
		return doctorCheck{
			Name:   "server_health",
			Status: doctorStatusFail,
			Detail: fmt.Sprintf("unreachable (%dms): %v", latencyMs, err),
			Hint:   "check network connectivity, DNS, proxy, or firewall settings",
		}, "", false
	}
	defer resp.Body.Close()

	dateHeader := resp.Header.Get("Date")
	if resp.StatusCode != http.StatusOK {
		return doctorCheck{
			Name:   "server_health",
			Status: doctorStatusFail,
			Detail: fmt.Sprintf("HTTP %d (%dms)", resp.StatusCode, latencyMs),
			Hint:   "verify the XNC server is running and healthy",
		}, dateHeader, false
	}

	var body struct {
		Status  string `json:"status"`
		Version string `json:"version"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		return doctorCheck{
			Name:   "server_health",
			Status: doctorStatusWarn,
			Detail: fmt.Sprintf("HTTP 200 (%dms) but unreadable JSON body: %v", latencyMs, err),
			Hint:   "verify the URL points to an XNC control plane (not a captive portal or proxy error page)",
		}, dateHeader, true
	}

	ver := body.Version
	if ver == "" {
		ver = "unknown"
	}
	if body.Status != "" && body.Status != "ok" {
		return doctorCheck{
			Name:   "server_health",
			Status: doctorStatusWarn,
			Detail: fmt.Sprintf("status=%s, server %s (%dms)", body.Status, ver, latencyMs),
		}, dateHeader, true
	}
	return doctorCheck{
		Name:   "server_health",
		Status: doctorStatusOK,
		Detail: fmt.Sprintf("reachable, server %s (%dms)", ver, latencyMs),
	}, dateHeader, true
}

func checkClockSkew(healthOK bool, dateHeader string) doctorCheck {
	if !healthOK {
		return doctorCheck{
			Name:   "clock_skew",
			Status: doctorStatusWarn,
			Detail: "skipped (server health check failed)",
		}
	}
	if strings.TrimSpace(dateHeader) == "" {
		return doctorCheck{
			Name:   "clock_skew",
			Status: doctorStatusWarn,
			Detail: "server response did not include a Date header",
		}
	}
	serverTime, err := http.ParseTime(dateHeader)
	if err != nil {
		return doctorCheck{
			Name:   "clock_skew",
			Status: doctorStatusWarn,
			Detail: fmt.Sprintf("unable to parse server Date header %q", dateHeader),
		}
	}

	skew := doctorNow().UTC().Sub(serverTime.UTC())
	absSkew := skew
	if absSkew < 0 {
		absSkew = -absSkew
	}
	skewStr := formatClockSkew(skew)

	switch {
	case absSkew > doctorClockFailThreshold:
		return doctorCheck{
			Name:   "clock_skew",
			Status: doctorStatusFail,
			Detail: fmt.Sprintf("clock skew %s exceeds 300s", skewStr),
			Hint:   "sync system clock via NTP; skew > 300s breaks JWT and session tickets",
		}
	case absSkew > doctorClockWarnThreshold:
		return doctorCheck{
			Name:   "clock_skew",
			Status: doctorStatusWarn,
			Detail: fmt.Sprintf("clock skew %s exceeds 60s", skewStr),
			Hint:   "sync system clock via NTP to prevent auth/ticket expiry issues",
		}
	default:
		return doctorCheck{
			Name:   "clock_skew",
			Status: doctorStatusOK,
			Detail: fmt.Sprintf("skew %s (within 60s tolerance)", skewStr),
		}
	}
}

func formatClockSkew(d time.Duration) string {
	d = d.Round(time.Second)
	if d > 0 {
		return "+" + d.String()
	}
	return d.String()
}

func checkAuthSession(server, token string) doctorCheck {
	if token == "" {
		return doctorCheck{
			Name:   "auth_session",
			Status: doctorStatusWarn,
			Detail: "not logged in (no token configured)",
			Hint:   "run xnc login",
		}
	}
	cl := NewClient(server, token)
	var resp struct {
		User struct {
			ID          string `json:"id"`
			Email       string `json:"email"`
			DisplayName string `json:"display_name"`
			IsAdmin     bool   `json:"is_admin"`
		} `json:"user"`
	}
	if e := cl.Do("GET", "/api/auth/me", nil, &resp); e != nil {
		hint := "check server connectivity or re-run xnc login"
		if e.Code == "UNAUTHORIZED" || e.Status == http.StatusUnauthorized {
			hint = "run xnc login"
		}
		return doctorCheck{
			Name:   "auth_session",
			Status: doctorStatusFail,
			Detail: e.Error(),
			Hint:   hint,
		}
	}
	return doctorCheck{
		Name:   "auth_session",
		Status: doctorStatusOK,
		Detail: fmt.Sprintf("authenticated as %s (is_admin=%v)", resp.User.Email, resp.User.IsAdmin),
	}
}

func checkProxyEnv() doctorCheck {
	keys := []string{"HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY", "http_proxy", "https_proxy", "all_proxy"}
	seen := make(map[string]bool)
	var active []string
	for _, k := range keys {
		v := strings.TrimSpace(os.Getenv(k))
		if v == "" {
			continue
		}
		upper := strings.ToUpper(k)
		if seen[upper] {
			continue
		}
		seen[upper] = true
		active = append(active, fmt.Sprintf("%s=%s", k, redactProxyURL(v)))
	}
	if len(active) == 0 {
		return doctorCheck{
			Name:   "proxy_env",
			Status: doctorStatusOK,
			Detail: "no proxy environment variables detected",
		}
	}
	return doctorCheck{
		Name:   "proxy_env",
		Status: doctorStatusWarn,
		Detail: "proxy configured: " + strings.Join(active, ", "),
		Hint:   "strict corporate proxies can break WebSocket upgrades with HTTP 200; add xnc.app,*.xnc.app to NO_PROXY if exec/shell/CU sessions fail",
	}
}

// redactProxyURL 隐藏代理地址中的用户名密码，防止诊断输出泄露凭据。
func redactProxyURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.User == nil {
		return raw
	}
	u.User = url.UserPassword("***", "***")
	return u.String()
}

func checkLocalAgent(ctx context.Context) doctorCheck {
	cctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	resp, err := agentctlRoundTrip(cctx, agentctlReq{Op: agentctlOpStatus})
	if err != nil {
		return doctorCheck{
			Name:   "local_agent",
			Status: doctorStatusOK,
			Detail: "not installed / not running (ok on pure client machines)",
			Hint:   "if this machine should be managed as a node, install XNC and ensure the agent service is running",
		}
	}
	if !resp.OK {
		return doctorCheck{
			Name:   "local_agent",
			Status: doctorStatusWarn,
			Detail: "agentctl returned error: " + resp.Error,
			Hint:   "check local agent service logs",
		}
	}
	ver := resp.Version
	if ver == "" {
		ver = "unknown"
	}
	switch resp.State {
	case agentctlStateOnline:
		return doctorCheck{
			Name:   "local_agent",
			Status: doctorStatusOK,
			Detail: fmt.Sprintf("online (version=%s, nodeId=%s, cluster=%s)", ver, resp.NodeID, resp.ClusterID),
		}
	case agentctlStateRegistered:
		return doctorCheck{
			Name:   "local_agent",
			Status: doctorStatusWarn,
			Detail: fmt.Sprintf("registered, offline (version=%s, nodeId=%s)", ver, resp.NodeID),
			Hint:   "agent is registered but not online; check network/proxy and agent-service.log",
		}
	case agentctlStateUnregistered:
		return doctorCheck{
			Name:   "local_agent",
			Status: doctorStatusWarn,
			Detail: fmt.Sprintf("installed, awaiting registration (version=%s)", ver),
			Hint:   "run xnc register to enroll this machine as a node",
		}
	default:
		return doctorCheck{
			Name:   "local_agent",
			Status: doctorStatusWarn,
			Detail: fmt.Sprintf("state=%s (version=%s)", resp.State, ver),
		}
	}
}

func printDoctorReport(r doctorReport) {
	w := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
	fmt.Fprintln(w, "STATUS\tCHECK\tDETAIL")
	for _, c := range r.Checks {
		tag := "[" + strings.ToUpper(c.Status) + "]"
		fmt.Fprintf(w, "%s\t%s\t%s\n", tag, c.Name, c.Detail)
		if c.Hint != "" {
			fmt.Fprintf(w, "\t\thint: %s\n", c.Hint)
		}
	}
	_ = w.Flush()
}
