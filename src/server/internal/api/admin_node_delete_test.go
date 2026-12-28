package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestAdminDeleteNode：平台 admin 调用 DELETE /api/nodes/{id}（即使非该 cluster
// 成员亦可兜底清理）：删除节点行（复用 WS NODE_DELETE 的 DeleteNode 落库）+
// 审计 node_delete {userId, nodeId} + 逐出在线控制连接（registry 移除 + Cancel）；
// 同 cluster 的非 owner（viewer）403；未认证 401；未知/非法 id 404；重复删除 404。
func TestAdminDeleteNode(t *testing.T) {
	env := NewTestEnv(t)
	srv := httptest.NewServer(env.Router)
	defer srv.Close()
	admin := env.AdminToken(t)
	adminID := env.AdminUUID(t)

	del := func(token, id string) *http.Response {
		t.Helper()
		return doJSON(t, srv.URL, "DELETE", "/api/nodes/"+id, token, "")
	}

	// viewer：default cluster 成员但非任何 cluster owner → 非 admin。
	viewID, viewTok := createUserViaAPI(t, srv.URL, admin, "viewer-del@t.local", "Viewer")
	require.Equal(t, 201, doJSON(t, srv.URL, "POST", "/api/clusters/default/members",
		admin, `{"user_id":"`+viewID+`","role":"viewer"}`).StatusCode)

	nodeID := env.EnrollNode(t, "WEB-ADM-DEL", "mid-adm-del")

	// 1. 未认证 → 401（JWT 中间件）
	assert.Equal(t, 401, del("", nodeID).StatusCode)
	// 2. 非 admin → 403（isAdminUser：任一 cluster owner 即 admin；viewer 不是）
	assert.Equal(t, 403, del(viewTok, nodeID).StatusCode)
	// 3. 未知/非法 id → 404（不泄漏存在性差异）
	assert.Equal(t, 404, del(admin, uuid.New().String()).StatusCode)
	assert.Equal(t, 404, del(admin, "not-a-uuid").StatusCode)

	// 4. 在线控制连接（模拟在线节点；删除后应被服务端逐出关闭）。
	live := dialControl(t, env, nodeID)

	// 5. admin 删除 → 200，节点行删除
	require.Equal(t, 200, del(admin, nodeID).StatusCode)
	_, err := env.Store.Q().GetNodeByID(context.Background(), mustUUID(nodeID))
	require.Error(t, err, "node row must be deleted")

	// 6. 审计 node_delete：actor=admin、target=node
	var action, actor string
	require.NoError(t, env.Store.Pool().QueryRow(t.Context(),
		`SELECT action, user_id::text FROM audit_logs
		 WHERE node_id=$1 AND action='node_delete'`, mustUUID(nodeID)).Scan(&action, &actor))
	assert.Equal(t, "node_delete", action)
	assert.Equal(t, adminID.String(), actor)

	// 7. 在线连接被逐出（服务端 Cancel → 读错误）+ registry 表项清除
	require.Eventually(t, func() bool {
		ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
		defer cancel()
		_, _, err := live.Read(ctx)
		return err != nil
	}, 5*time.Second, 100*time.Millisecond, "live control connection must be closed after admin delete")
	assert.Nil(t, env.reg.Get(nodeID), "registry entry must be removed")

	// 8. 重复删除 → 404（行已不存在；管理端删除不按幂等成功处理——与 WS
	// NODE_DELETE 的幂等语义不同，HTTP 侧 404 更利于排障）
	assert.Equal(t, 404, del(admin, nodeID).StatusCode)
}

// TestClusterOwnerDeleteNode：验证 cluster owner 可删除本 cluster 的机器
// （含 disabled 状态）并驱逐在线连接、写审计；其他 cluster 的 owner 非成员
// 返回 404（不泄漏存在性）；本 cluster 的 operator/viewer 返回 403；平台 admin
// 仍可跨 cluster 兜底删除。
func TestClusterOwnerDeleteNode(t *testing.T) {
	env := NewTestEnv(t)
	srv := httptest.NewServer(env.Router)
	defer srv.Close()
	admin := env.AdminToken(t)

	del := func(token, id string) *http.Response {
		t.Helper()
		return doJSON(t, srv.URL, "DELETE", "/api/nodes/"+id, token, "")
	}

	ownerAID, ownerATok := createUserViaAPI(t, srv.URL, admin, "ownera-del@t.local", "OwnerA")
	_, ownerBTok := createUserViaAPI(t, srv.URL, admin, "ownerb-del@t.local", "OwnerB")
	opAID, opATok := createUserViaAPI(t, srv.URL, admin, "opa-del@t.local", "OpA")
	viewAID, viewATok := createUserViaAPI(t, srv.URL, admin, "viewa-del@t.local", "ViewA")

	teamA := createOwnedCluster(t, srv, ownerATok, "team-a-del")
	teamB := createOwnedCluster(t, srv, ownerBTok, "team-b-del")

	require.Equal(t, 201, doJSON(t, srv.URL, "POST", "/api/clusters/"+teamA+"/members",
		ownerATok, `{"user_id":"`+opAID+`","role":"operator"}`).StatusCode)
	require.Equal(t, 201, doJSON(t, srv.URL, "POST", "/api/clusters/"+teamA+"/members",
		ownerATok, `{"user_id":"`+viewAID+`","role":"viewer"}`).StatusCode)

	nodeA1, privA1 := enrollMachineWithKey(t, srv, ownerATok, teamA, "TEAM-A-1", "mid-teama-1")
	env.nodes[nodeA1] = privA1
	live := dialControl(t, env, nodeA1)

	// 1. 其他 cluster owner 非 team-a 成员 → 404（不泄漏存在性），节点仍在
	assert.Equal(t, 404, del(ownerBTok, nodeA1).StatusCode)
	// 2. 同 cluster operator / viewer → 403，节点仍在
	assert.Equal(t, 403, del(opATok, nodeA1).StatusCode)
	assert.Equal(t, 403, del(viewATok, nodeA1).StatusCode)
	_, err := env.Store.Q().GetNodeByID(context.Background(), mustUUID(nodeA1))
	require.NoError(t, err, "node must still exist after rejected deletes")

	// 3. team-a owner（非平台 admin）删除在线节点 → 200，行删 + 审计 + 连接被逐出
	require.Equal(t, 200, del(ownerATok, nodeA1).StatusCode)
	_, err = env.Store.Q().GetNodeByID(context.Background(), mustUUID(nodeA1))
	require.Error(t, err, "node row must be deleted by cluster owner")

	var action, actor, clusterID string
	require.NoError(t, env.Store.Pool().QueryRow(t.Context(),
		`SELECT action, user_id::text, cluster_id::text FROM audit_logs
		 WHERE node_id=$1 AND action='node_delete'`, mustUUID(nodeA1)).Scan(&action, &actor, &clusterID))
	assert.Equal(t, "node_delete", action)
	assert.Equal(t, ownerAID, actor)
	assert.Equal(t, teamA, clusterID)

	require.Eventually(t, func() bool {
		ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
		defer cancel()
		_, _, err := live.Read(ctx)
		return err != nil
	}, 5*time.Second, 100*time.Millisecond, "live control connection must be closed after owner delete")
	assert.Nil(t, env.reg.Get(nodeA1), "registry entry must be removed")

	// 4. disabled 节点仍可被本 cluster owner 删除 → 200
	nodeA2 := enrollMachine(t, srv, ownerATok, teamA, "TEAM-A-2", "mid-teama-2")
	require.Equal(t, 204, doJSON(t, srv.URL, "POST", "/api/nodes/"+nodeA2+"/disable", ownerATok, "").StatusCode)
	require.Equal(t, 200, del(ownerATok, nodeA2).StatusCode)
	_, err = env.Store.Q().GetNodeByID(context.Background(), mustUUID(nodeA2))
	require.Error(t, err, "disabled node must be deletable by cluster owner")

	// 5. 平台 admin 非 team-b 成员仍可兜底删除 → 200
	nodeB1 := enrollMachine(t, srv, ownerBTok, teamB, "TEAM-B-1", "mid-teamb-1")
	require.Equal(t, 200, del(admin, nodeB1).StatusCode)
	_, err = env.Store.Q().GetNodeByID(context.Background(), mustUUID(nodeB1))
	require.Error(t, err, "node must be deletable by platform admin")
}
