package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"xnc/server/internal/auth"
)

func TestSecurityRegressions(t *testing.T) {
	env := NewTestEnv(t)

	// 创建普通非管理员用户（viewer 语义）并获取 JWT。
	reqCreate, _ := http.NewRequest("POST", env.srv.URL+"/api/users",
		strings.NewReader(`{"email":"viewer@t.local","display_name":"V","password":"password123"}`))
	reqCreate.Header.Set("Authorization", "Bearer "+env.AdminToken(t))
	resp, err := http.DefaultClient.Do(reqCreate)
	require.NoError(t, err)
	require.Equal(t, 201, resp.StatusCode)
	var created struct {
		ID string `json:"id"`
	}
	require.NoError(t, decodeJSON(resp.Body, &created))
	_ = resp.Body.Close()

	viewerTok, err := auth.MakeTokenWithVersion(env.Cfg.JWTSecret, created.ID, 1, time.Hour)
	require.NoError(t, err)

	// 1. /api/rtv/stats 权限分级：未认证 401；非管理员 200 但脱敏（不含 hosts）；管理员 200 且含 hosts。
	reqStatsNoAuth, _ := http.NewRequest("GET", env.srv.URL+"/api/rtv/stats", nil)
	respStatsNoAuth, err := http.DefaultClient.Do(reqStatsNoAuth)
	require.NoError(t, err)
	_ = respStatsNoAuth.Body.Close()
	require.Equal(t, 401, respStatsNoAuth.StatusCode)

	reqStats, _ := http.NewRequest("GET", env.srv.URL+"/api/rtv/stats", nil)
	reqStats.Header.Set("Authorization", "Bearer "+viewerTok)
	respStats, err := http.DefaultClient.Do(reqStats)
	require.NoError(t, err)
	var viewerStats map[string]any
	require.NoError(t, decodeJSON(respStats.Body, &viewerStats))
	_ = respStats.Body.Close()
	require.Equal(t, 200, respStats.StatusCode)
	_, hasHostsViewer := viewerStats["hosts"]
	require.False(t, hasHostsViewer, "non-admin /api/rtv/stats must redact hosts")

	reqStatsAdmin, _ := http.NewRequest("GET", env.srv.URL+"/api/rtv/stats", nil)
	reqStatsAdmin.Header.Set("Authorization", "Bearer "+env.AdminToken(t))
	respStatsAdmin, err := http.DefaultClient.Do(reqStatsAdmin)
	require.NoError(t, err)
	var adminStats map[string]any
	require.NoError(t, decodeJSON(respStatsAdmin.Body, &adminStats))
	_ = respStatsAdmin.Body.Close()
	require.Equal(t, 200, respStatsAdmin.StatusCode)
	_, hasHostsAdmin := adminStats["hosts"]
	require.True(t, hasHostsAdmin, "admin /api/rtv/stats must include hosts")

	// 2. 禁用节点在 agent 重连与断连后必须保持 disabled。
	nodeID := env.EnrollNode(t, "dis-host", "mach-dis-reg")
	reqDis, _ := http.NewRequest("POST", env.srv.URL+"/api/nodes/"+nodeID+"/disable", nil)
	reqDis.Header.Set("Authorization", "Bearer "+env.AdminToken(t))
	respDis, err := http.DefaultClient.Do(reqDis)
	require.NoError(t, err)
	_ = respDis.Body.Close()
	require.Equal(t, 204, respDis.StatusCode)

	c := dialControl(t, env, nodeID)
	nid, err := uuid.Parse(nodeID)
	require.NoError(t, err)
	node, err := env.Store.Q().GetNodeByID(context.Background(), nid)
	require.NoError(t, err)
	require.Equal(t, "disabled", node.Status, "reconnect must not erase disabled status")
	_ = c.CloseNow()

	require.Eventually(t, func() bool {
		cur, gerr := env.Store.Q().GetNodeByID(context.Background(), nid)
		return gerr == nil && cur.Status == "disabled"
	}, 2*time.Second, 20*time.Millisecond)

	// 3. 删除曾经在共享团队集群创建过 enrollment token 的用户不得报 500 (FK 23503)。
	teamID := createOwnedCluster(t, env.srv, env.AdminToken(t), "shared-enroll-team")
	reqAddMem, _ := http.NewRequest("POST", env.srv.URL+"/api/clusters/"+teamID+"/members",
		strings.NewReader(`{"email":"viewer@t.local","role":"owner"}`))
	reqAddMem.Header.Set("Authorization", "Bearer "+env.AdminToken(t))
	respAdd, err := http.DefaultClient.Do(reqAddMem)
	require.NoError(t, err)
	_ = respAdd.Body.Close()
	require.True(t, respAdd.StatusCode == 200 || respAdd.StatusCode == 201 || respAdd.StatusCode == 204)

	reqTok, _ := http.NewRequest("POST", env.srv.URL+"/api/clusters/"+teamID+"/enrollment-tokens",
		strings.NewReader(`{}`))
	reqTok.Header.Set("Authorization", "Bearer "+viewerTok)
	respTok, err := http.DefaultClient.Do(reqTok)
	require.NoError(t, err)
	_ = respTok.Body.Close()
	require.Equal(t, 201, respTok.StatusCode)

	reqDel, _ := http.NewRequest("DELETE", env.srv.URL+"/api/users/"+created.ID, nil)
	reqDel.Header.Set("Authorization", "Bearer "+env.AdminToken(t))
	respDel, err := http.DefaultClient.Do(reqDel)
	require.NoError(t, err)
	_ = respDel.Body.Close()
	require.Equal(t, 204, respDel.StatusCode)

	// 4. /install.sh 拒绝含 Shell 元字符的 Host 头。
	rr := httptest.NewRecorder()
	reqBadHost := httptest.NewRequest("GET", "/install.sh", nil)
	reqBadHost.Host = "$(id)"
	env.Router.ServeHTTP(rr, reqBadHost)
	require.Equal(t, 400, rr.Code)
}
