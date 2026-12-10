package api

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"xnc/server/internal/config"
	"xnc/server/internal/registry"
	"xnc/server/internal/version"
)

func TestHealth(t *testing.T) {
	h := NewRouter(nil, config.Config{}, nil) // Phase1 前期允许 nil store；health 不触库
	srv := httptest.NewServer(h)
	defer srv.Close()

	resp, err := http.Get(srv.URL + "/api/health")
	require.NoError(t, err)
	defer resp.Body.Close()
	assert.Equal(t, http.StatusOK, resp.StatusCode)

	// version 字段 = 注入变量（测试构建未注入 → 0.0.0-dev 占位）。
	var body map[string]string
	require.NoError(t, json.NewDecoder(resp.Body).Decode(&body))
	assert.Equal(t, version.Version, body["version"])
}

func TestHeadInstallScriptAndAppClose(t *testing.T) {
	app := NewApp(nil, config.Config{}, nil)
	defer func() { require.NoError(t, app.Close()) }()
	srv := httptest.NewServer(app)
	defer srv.Close()

	resp, err := http.Head(srv.URL + "/install.sh")
	require.NoError(t, err)
	defer resp.Body.Close()
	assert.Equal(t, http.StatusOK, resp.StatusCode)
	assert.Equal(t, "text/x-shellscript; charset=utf-8", resp.Header.Get("Content-Type"))
	assert.Greater(t, resp.ContentLength, int64(0))
}

func TestPrometheusMetricsEndpoint(t *testing.T) {
	reg := registry.New()
	reg.Add(&registry.NodeConn{NodeID: "n-1"})
	app := NewApp(nil, config.Config{}, reg)
	defer func() { require.NoError(t, app.Close()) }()
	srv := httptest.NewServer(app)
	defer srv.Close()

	resp, err := http.Get(srv.URL + "/metrics")
	require.NoError(t, err)
	defer resp.Body.Close()
	assert.Equal(t, http.StatusOK, resp.StatusCode)
	assert.True(t, strings.HasPrefix(resp.Header.Get("Content-Type"), "text/plain"))
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	text := string(body)
	assert.Contains(t, text, "xnc_build_info")
	assert.Contains(t, text, "xnc_nodes_online 1")
	assert.Contains(t, text, `xnc_sessions_active{kind="computer-use"} 0`)
	assert.Contains(t, text, "xnc_relays_online 0")
}

func TestLoginRateLimitTriggered(t *testing.T) {
	app := NewApp(nil, config.Config{RateLimitEnabled: true}, registry.New())
	defer func() { require.NoError(t, app.Close()) }()
	srv := httptest.NewServer(app)
	defer srv.Close()

	// 空请求体触发 400（不触 DB），连续超过每 IP 20 次配额后必须返回 429。
	got429 := false
	for i := 0; i < 25; i++ {
		resp, err := http.Post(srv.URL+"/api/auth/login", "application/json", strings.NewReader("{bad"))
		require.NoError(t, err)
		_ = resp.Body.Close()
		if resp.StatusCode == http.StatusTooManyRequests {
			got429 = true
			break
		}
	}
	assert.True(t, got429, "expected 429 RATE_LIMITED after exceeding login IP quota")
}
