package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func clearProxyEnv(t *testing.T) {
	t.Helper()
	for _, k := range []string{"HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY", "http_proxy", "https_proxy", "all_proxy"} {
		t.Setenv(k, "")
	}
}

func doctorCheckMap(t *testing.T, checks []doctorCheck) map[string]doctorCheck {
	t.Helper()
	m := make(map[string]doctorCheck, len(checks))
	for _, c := range checks {
		m[c.Name] = c
	}
	return m
}

func TestDoctorHealthyJSONAndTable(t *testing.T) {
	isolatedHome(t)
	clearProxyEnv(t)

	fixedNow := time.Date(2026, 12, 10, 8, 0, 0, 0, time.UTC)
	oldNow := doctorNow
	doctorNow = func() time.Time { return fixedNow }
	t.Cleanup(func() { doctorNow = oldNow })

	(&fakeAgentctl{
		respond: func(req agentctlReq) agentctlResp {
			return agentctlResp{
				OK:        true,
				State:     agentctlStateOnline,
				NodeID:    "node-123",
				ClusterID: "prod",
				Version:   "0.10.42",
			}
		},
	}).install(t)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Date", fixedNow.Add(-5*time.Second).Format(http.TimeFormat))
		switch r.URL.Path {
		case "/api/health":
			assert.Contains(t, r.Header.Get("User-Agent"), "xnc-cli/")
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"status":"ok","version":"0.10.42"}`))
		case "/api/auth/me":
			assert.Equal(t, "Bearer valid-tk", r.Header.Get("Authorization"))
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"user":{"id":"u1","email":"ops@xnc.app","display_name":"Ops","is_admin":true}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	// JSON 模式
	out, code := captureStdout(t, func() int {
		return runCLI(t.Context(), []string{"doctor", "--json", "--server", srv.URL, "--token", "valid-tk"})
	})
	require.Equal(t, 0, code)

	var env struct {
		OK   bool         `json:"ok"`
		Data doctorReport `json:"data"`
	}
	require.NoError(t, json.Unmarshal([]byte(out), &env))
	assert.True(t, env.OK)
	assert.True(t, env.Data.Healthy)
	assert.Equal(t, srv.URL, env.Data.Server)
	assert.Equal(t, cliVersion, env.Data.Version)

	cm := doctorCheckMap(t, env.Data.Checks)
	require.Len(t, cm, 6)
	assert.Equal(t, doctorStatusOK, cm["cli_version"].Status)
	assert.Equal(t, doctorStatusOK, cm["server_health"].Status)
	assert.Contains(t, cm["server_health"].Detail, "0.10.42")
	assert.Equal(t, doctorStatusOK, cm["clock_skew"].Status)
	assert.Equal(t, doctorStatusOK, cm["auth_session"].Status)
	assert.Contains(t, cm["auth_session"].Detail, "ops@xnc.app")
	assert.Contains(t, cm["auth_session"].Detail, "is_admin=true")
	assert.Equal(t, doctorStatusOK, cm["proxy_env"].Status)
	assert.Equal(t, doctorStatusOK, cm["local_agent"].Status)
	assert.Contains(t, cm["local_agent"].Detail, "online")

	// 人类可读表格模式
	tableOut, code2 := captureStdout(t, func() int {
		return runCLI(t.Context(), []string{"doctor", "--server", srv.URL, "--token", "valid-tk"})
	})
	require.Equal(t, 0, code2)
	assert.Contains(t, tableOut, "[OK]")
	assert.Contains(t, tableOut, "server_health")
	assert.Contains(t, tableOut, "ops@xnc.app")
}

func TestDoctorClockSkewWarnAndFail(t *testing.T) {
	isolatedHome(t)
	clearProxyEnv(t)
	unreachablePipe(t)

	fixedNow := time.Date(2026, 12, 10, 8, 0, 0, 0, time.UTC)
	oldNow := doctorNow
	doctorNow = func() time.Time { return fixedNow }
	t.Cleanup(func() { doctorNow = oldNow })

	cases := []struct {
		name       string
		serverTime time.Time
		wantStatus string
		wantExit   int
		wantOK     bool
	}{
		{
			name:       "warn above 60s",
			serverTime: fixedNow.Add(-90 * time.Second),
			wantStatus: doctorStatusWarn,
			wantExit:   0,
			wantOK:     true,
		},
		{
			name:       "fail above 300s",
			serverTime: fixedNow.Add(-400 * time.Second),
			wantStatus: doctorStatusFail,
			wantExit:   1,
			wantOK:     false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Date", tc.serverTime.Format(http.TimeFormat))
				w.Header().Set("Content-Type", "application/json")
				if r.URL.Path == "/api/health" {
					_, _ = w.Write([]byte(`{"status":"ok","version":"0.10.42"}`))
					return
				}
				if r.URL.Path == "/api/auth/me" {
					_, _ = w.Write([]byte(`{"user":{"id":"u1","email":"a@b.com","is_admin":false}}`))
					return
				}
				http.NotFound(w, r)
			}))
			defer srv.Close()

			out, code := captureStdout(t, func() int {
				return runCLI(t.Context(), []string{"doctor", "--json", "--server", srv.URL, "--token", "tk"})
			})
			assert.Equal(t, tc.wantExit, code)
			var env struct {
				OK   bool         `json:"ok"`
				Data doctorReport `json:"data"`
			}
			require.NoError(t, json.Unmarshal([]byte(out), &env))
			assert.Equal(t, tc.wantOK, env.OK)
			cm := doctorCheckMap(t, env.Data.Checks)
			assert.Equal(t, tc.wantStatus, cm["clock_skew"].Status)
			assert.Equal(t, doctorStatusOK, cm["local_agent"].Status)
			assert.Contains(t, cm["local_agent"].Detail, "pure client")
		})
	}
}

func TestDoctorAuthProxyAndUnregisteredAgent(t *testing.T) {
	isolatedHome(t)
	clearProxyEnv(t)
	t.Setenv("HTTPS_PROXY", "http://alice:supersecret@proxy.corp.local:8080")

	(&fakeAgentctl{
		respond: func(req agentctlReq) agentctlResp {
			return agentctlResp{
				OK:      true,
				State:   agentctlStateUnregistered,
				Version: "0.10.42",
			}
		},
	}).install(t)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/health":
			_, _ = w.Write([]byte(`{"status":"ok","version":"0.10.42"}`))
		case "/api/auth/me":
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":{"code":"UNAUTHORIZED","message":"token expired"}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	// 1. 无 token → auth_session 为 warn + 提示 run xnc login；整体 exit 0
	outNoTk, codeNoTk := captureStdout(t, func() int {
		return runCLI(t.Context(), []string{"doctor", "--json", "--server", srv.URL})
	})
	require.Equal(t, 0, codeNoTk)
	var env1 struct {
		OK   bool         `json:"ok"`
		Data doctorReport `json:"data"`
	}
	require.NoError(t, json.Unmarshal([]byte(outNoTk), &env1))
	assert.True(t, env1.OK)
	cm1 := doctorCheckMap(t, env1.Data.Checks)
	assert.Equal(t, doctorStatusWarn, cm1["auth_session"].Status)
	assert.Contains(t, cm1["auth_session"].Hint, "xnc login")
	assert.Equal(t, doctorStatusWarn, cm1["proxy_env"].Status)
	assert.NotContains(t, cm1["proxy_env"].Detail, "supersecret", "proxy credentials must be redacted")
	assert.Contains(t, cm1["proxy_env"].Hint, "WebSocket")
	assert.Equal(t, doctorStatusWarn, cm1["local_agent"].Status)
	assert.Contains(t, cm1["local_agent"].Hint, "xnc register")

	// 2. 过期 token → auth_session 为 fail + 提示 run xnc login；整体 exit 1
	outBadTk, codeBadTk := captureStdout(t, func() int {
		return runCLI(t.Context(), []string{"doctor", "--json", "--server", srv.URL, "--token", "expired-tk"})
	})
	require.Equal(t, 1, codeBadTk)
	var env2 struct {
		OK   bool         `json:"ok"`
		Data doctorReport `json:"data"`
	}
	require.NoError(t, json.Unmarshal([]byte(outBadTk), &env2))
	assert.False(t, env2.OK)
	cm2 := doctorCheckMap(t, env2.Data.Checks)
	assert.Equal(t, doctorStatusFail, cm2["auth_session"].Status)
	assert.Contains(t, cm2["auth_session"].Hint, "xnc login")
}
