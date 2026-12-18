package api

// cu_handlers_test.go — computer-use 端点集成测试(2026-11-13 原生设计
// §8):RBAC(viewer 403 / operator 202)、限额(XNC_CU_PER_NODE 默认 2)、
// relay sdata 路由(CU 是非 desktop kind,与 exec 同路径)。

import (
	"context"
	"strconv"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"xnc/proto"
	"xnc/server/internal/config"
)

// TestCuStartRBAC:viewer 403;operator 202 且响应含 sessionId/wsUrl。
func TestCuStartRBAC(t *testing.T) {
	f := newRBACFixture(t)

	resp := doJSON(t, f.srv.URL, http.MethodPost, "/api/nodes/"+f.nodeID+"/computer-use",
		f.tokens["viewer"], `{}`)
	defer resp.Body.Close()
	assert.Equal(t, http.StatusForbidden, resp.StatusCode)

	resp2 := doJSON(t, f.srv.URL, http.MethodPost, "/api/nodes/"+f.nodeID+"/computer-use",
		f.tokens["operator"], `{"budget":500}`)
	defer resp2.Body.Close()
	require.Equal(t, http.StatusAccepted, resp2.StatusCode)
	var created struct {
		SessionID    string `json:"sessionId"`
		WebsocketURL string `json:"websocketUrl"`
	}
	require.NoError(t, json.NewDecoder(resp2.Body).Decode(&created))
	assert.NotEmpty(t, created.SessionID)
	assert.Contains(t, created.WebsocketURL, "/api/session/")
}

// TestCuPerNodeLimit:默认上限 2,第三个会话 409 SESSION_LIMITED。
func TestCuPerNodeLimit(t *testing.T) {
	f := newRBACFixture(t)
	open := func() int {
		resp := doJSON(t, f.srv.URL, http.MethodPost, "/api/nodes/"+f.nodeID+"/computer-use",
			f.tokens["operator"], `{}`)
		defer resp.Body.Close()
		return resp.StatusCode
	}
	require.Equal(t, http.StatusAccepted, open())
	require.Equal(t, http.StatusAccepted, open())
	require.Equal(t, http.StatusConflict, open())
}

// TestCuRoutedViaRelay:宣告 sdata 端点的 relay 在池 → CU 双腿 URL 指向
// relay(与 exec 同路由,spec §3.6"数据面零改动"验证)。
func TestCuRoutedViaRelay(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	require.NoError(t, err)
	pubHex := hex.EncodeToString(pub)
	env := newTestEnvWithCfg(t, func(c *config.Config) {
		c.RTVRelayAllowlist = []string{pubHex}
	})
	nodeID := env.EnrollNode(t, "WEB-CU3", "mid-cu3")
	ctrl := dialControl(t, env, nodeID)

	relayID := fakeRelayWithKey(t, env, priv, pubHex, []proto.EndpointDesc{
		{Transport: "sdata", Host: "relay.test", Port: 443},
	})
	require.NotEmpty(t, relayID)
	time.Sleep(300 * time.Millisecond)

	req, _ := http.NewRequest(http.MethodPost, env.srv.URL+"/api/nodes/"+nodeID+"/computer-use", strings.NewReader(`{}`))
	req.Header.Set("Authorization", "Bearer "+env.AdminToken(t))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "xnc-cli/0.3.1")
	resp, err := env.srv.Client().Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()
	require.Equal(t, http.StatusAccepted, resp.StatusCode)
	var created struct {
		SessionID    string `json:"sessionId"`
		WebsocketURL string `json:"websocketUrl"`
	}
	require.NoError(t, json.NewDecoder(resp.Body).Decode(&created))
	assert.True(t, strings.HasPrefix(created.WebsocketURL, "wss://relay.test:443/api/session/"),
		"CU client leg must point at relay, got %s", created.WebsocketURL)

	// agent 侧 SESSION_OPEN 同样指向 relay 数据腿,kind 正确下发。
	rctx, rcancel := context.WithTimeout(context.Background(), 5*time.Second)
	_, data, err := ctrl.Read(rctx)
	rcancel()
	require.NoError(t, err)
	var openMsg proto.Message
	require.NoError(t, json.Unmarshal(data, &openMsg))
	require.Equal(t, proto.TypeSessionOpen, openMsg.Type)
	var so proto.SessionOpen
	require.NoError(t, openMsg.Decode(&so))
	assert.Equal(t, proto.KindComputerUse, so.Kind)
	assert.True(t, strings.HasPrefix(so.WsURL, "wss://relay.test:443/api/agent/session?token="),
		"CU agent leg must point at relay, got %s", so.WsURL)
}

// TestCuBudgetBounds:预算校验 -1/20001 → 400;0/20000 → 202。
func TestCuBudgetBounds(t *testing.T) {
	f := newRBACFixture(t)
	for _, bad := range []int{-1, 20001} {
		resp := doJSON(t, f.srv.URL, http.MethodPost, "/api/nodes/"+f.nodeID+"/computer-use",
			f.tokens["operator"], `{"budget":`+strconv.Itoa(bad)+`}`)
		defer resp.Body.Close()
		require.Equal(t, http.StatusBadRequest, resp.StatusCode, "budget %d", bad)
	}
	for _, good := range []int{0, 20000} {
		resp := doJSON(t, f.srv.URL, http.MethodPost, "/api/nodes/"+f.nodeID+"/computer-use",
			f.tokens["operator"], `{"budget":`+strconv.Itoa(good)+`}`)
		defer resp.Body.Close()
		require.Equal(t, http.StatusAccepted, resp.StatusCode, "budget %d", good)
	}
}

// TestCuParamsPassthrough:budget/globalInput 经 Params 透传到 SESSION_OPEN
// (P2 审查回归防线:CLI 旗标 → 请求体 → agent 的整条链)。
func TestCuParamsPassthrough(t *testing.T) {
	env := NewTestEnv(t)
	nodeID := env.EnrollNode(t, "WEB-CUP", "mid-cup")
	ctrl := dialControl(t, env, nodeID)

	resp := doJSON(t, env.srv.URL, http.MethodPost, "/api/nodes/"+nodeID+"/computer-use",
		env.AdminToken(t), `{"budget":555,"globalInput":true}`)
	defer resp.Body.Close()
	require.Equal(t, http.StatusAccepted, resp.StatusCode)

	rctx, rcancel := context.WithTimeout(context.Background(), 5*time.Second)
	_, data, err := ctrl.Read(rctx)
	rcancel()
	require.NoError(t, err)
	var openMsg proto.Message
	require.NoError(t, json.Unmarshal(data, &openMsg))
	require.Equal(t, proto.TypeSessionOpen, openMsg.Type)
	var so proto.SessionOpen
	require.NoError(t, openMsg.Decode(&so))
	require.Equal(t, proto.KindComputerUse, so.Kind)
	var p proto.ComputerUseParams
	require.NoError(t, json.Unmarshal(so.Params, &p))
	assert.Equal(t, 555, p.Budget)
	assert.True(t, p.GlobalInput)
}
