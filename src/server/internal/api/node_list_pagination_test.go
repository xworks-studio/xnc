package api

import (
	"fmt"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestListNodesPagination(t *testing.T) {
	env := NewTestEnv(t)
	srv := httptest.NewServer(env.Router)
	t.Cleanup(srv.Close)

	admin := env.AdminToken(t)
	cluster := createOwnedCluster(t, srv, admin, "page-team")
	for i := 0; i < 4; i++ {
		name := fmt.Sprintf("NODE-%02d", i)
		mid := fmt.Sprintf("mid-page-%02d", i)
		_, _ = enrollMachineWithKey(t, srv, admin, cluster, name, mid)
	}

	getPage := func(qs string) ([]map[string]any, string) {
		t.Helper()
		resp := doJSON(t, srv.URL, "GET", "/api/nodes"+qs, admin, "")
		defer resp.Body.Close()
		require.Equal(t, 200, resp.StatusCode)
		var rows []map[string]any
		require.NoError(t, decodeJSON(resp.Body, &rows))
		return rows, resp.Header.Get("X-Total-Count")
	}

	all, total := getPage("?clusterId=" + cluster)
	require.Equal(t, "4", total)
	require.Len(t, all, 4)

	p1, t1 := getPage("?clusterId=" + cluster + "&limit=2&offset=0")
	require.Equal(t, "4", t1)
	require.Len(t, p1, 2)

	p2, t2 := getPage("?clusterId=" + cluster + "&limit=2&offset=2")
	require.Equal(t, "4", t2)
	require.Len(t, p2, 2)
	require.NotEqual(t, p1[0]["id"], p2[0]["id"])

	empty, t3 := getPage("?clusterId=" + cluster + "&offset=99")
	require.Equal(t, "4", t3)
	require.Empty(t, empty)
}
