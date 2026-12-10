package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"xnc/proto"
)

// mcpTestRPC 发送一条 JSON-RPC 请求并读取单行响应（用 io.Pipe 模拟真实 stdio）。
type mcpTestHarness struct {
	t      *testing.T
	pw     *io.PipeWriter
	br     *bufio.Reader
	errBuf *bytes.Buffer
	done   chan error
	srv    *mcpServer
}

func startMCPHarness(t *testing.T, cl *Client) *mcpTestHarness {
	t.Helper()
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	errBuf := &bytes.Buffer{}
	s := newMCPServer(func() (*Client, error) {
		if cl == nil {
			return nil, io.EOF
		}
		return cl, nil
	}, inR, outW, errBuf)

	done := make(chan error, 1)
	go func() {
		defer outW.Close()
		defer s.Close()
		done <- s.Serve(t.Context())
	}()

	h := &mcpTestHarness{
		t:      t,
		pw:     inW,
		br:     bufio.NewReader(outR),
		errBuf: errBuf,
		done:   done,
		srv:    s,
	}
	t.Cleanup(func() {
		_ = inW.Close()
		<-done
	})
	return h
}

func (h *mcpTestHarness) sendRaw(line string) {
	h.t.Helper()
	_, err := io.WriteString(h.pw, line+"\n")
	require.NoError(h.t, err)
}

func (h *mcpTestHarness) call(id int, method string, params any) mcpResponse {
	h.t.Helper()
	req := map[string]any{
		"jsonrpc": "2.0",
		"id":      id,
		"method":  method,
	}
	if params != nil {
		req["params"] = params
	}
	b, err := json.Marshal(req)
	require.NoError(h.t, err)
	h.sendRaw(string(b))

	line, err := h.br.ReadBytes('\n')
	require.NoError(h.t, err)
	var resp mcpResponse
	require.NoError(h.t, json.Unmarshal(line, &resp), "stdout must be valid JSON-RPC: %q", string(line))
	assert.Equal(h.t, "2.0", resp.JSONRPC)
	return resp
}

func decodeToolResult(t *testing.T, resp mcpResponse) (mcpToolResult, string) {
	t.Helper()
	require.Nil(t, resp.Error, "unexpected rpc error: %+v", resp.Error)
	raw, err := json.Marshal(resp.Result)
	require.NoError(t, err)
	var tr mcpToolResult
	require.NoError(t, json.Unmarshal(raw, &tr))
	require.Len(t, tr.Content, 1)
	assert.Equal(t, "text", tr.Content[0].Type)
	return tr, tr.Content[0].Text
}

func TestMCPProtocolLifecycleAndToolsList(t *testing.T) {
	h := startMCPHarness(t, NewClient("http://127.0.0.1:1", "tk"))

	// 1. initialize
	initResp := h.call(1, "initialize", map[string]any{
		"protocolVersion": "2024-11-05",
		"clientInfo":      map[string]any{"name": "test-client", "version": "1.0"},
	})
	require.Nil(t, initResp.Error)
	initMap, ok := initResp.Result.(map[string]any)
	require.True(t, ok)
	assert.Equal(t, "2024-11-05", initMap["protocolVersion"])
	si := initMap["serverInfo"].(map[string]any)
	assert.Equal(t, "xnc", si["name"])
	assert.Equal(t, cliVersion, si["version"])
	caps := initMap["capabilities"].(map[string]any)
	assert.Contains(t, caps, "tools")

	// 2. notifications/initialized 必须静默（不回任何行），紧接着 ping 验证顺序对齐。
	h.sendRaw(`{"jsonrpc":"2.0","method":"notifications/initialized"}`)
	pingResp := h.call(2, "ping", nil)
	require.Nil(t, pingResp.Error)
	assert.Equal(t, "2", string(pingResp.ID))

	// 3. tools/list 返回全部 8 个工具与强 JSON Schema。
	listResp := h.call(3, "tools/list", nil)
	require.Nil(t, listResp.Error)
	raw, err := json.Marshal(listResp.Result)
	require.NoError(t, err)
	var listed struct {
		Tools []mcpToolDef `json:"tools"`
	}
	require.NoError(t, json.Unmarshal(raw, &listed))
	wantNames := []string{
		"xnc_list_nodes", "xnc_exec", "xnc_upload_file", "xnc_download_file",
		"xnc_cu_apps", "xnc_cu_snapshot", "xnc_cu_act", "xnc_cu_close",
	}
	gotNames := make([]string, 0, len(listed.Tools))
	for _, td := range listed.Tools {
		gotNames = append(gotNames, td.Name)
		assert.Equal(t, "object", td.InputSchema["type"], "tool %s schema type", td.Name)
		assert.NotEmpty(t, td.Description, "tool %s description", td.Name)
	}
	assert.ElementsMatch(t, wantNames, gotNames)

	// 4. 未知方法 → -32601；未知工具 → -32602；畸形 JSON → -32700。
	unknownMethod := h.call(4, "resources/list", nil)
	require.NotNil(t, unknownMethod.Error)
	assert.Equal(t, rpcErrMethodNotFound, unknownMethod.Error.Code)

	unknownTool := h.call(5, "tools/call", map[string]any{"name": "no_such_tool"})
	require.NotNil(t, unknownTool.Error)
	assert.Equal(t, rpcErrInvalidParams, unknownTool.Error.Code)

	h.sendRaw("{not-valid-json")
	badLine, err := h.br.ReadBytes('\n')
	require.NoError(t, err)
	var parseResp mcpResponse
	require.NoError(t, json.Unmarshal(badLine, &parseResp))
	require.NotNil(t, parseResp.Error)
	assert.Equal(t, rpcErrParse, parseResp.Error.Code)
}

func TestMCPListNodesAndExec(t *testing.T) {
	var gotClusterFilter string
	var gotExecBody map[string]any

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/nodes" && r.Method == "GET":
			assert.Equal(t, "Bearer tk", r.Header.Get("Authorization"))
			gotClusterFilter = r.URL.Query().Get("clusterId")
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`[` +
				`{"id":"` + execNodeUUID + `","name":"win-01","cluster":"prod","hostname":"WIN01",` +
				`"os_version":"Windows 11","agent_version":"0.10.42","shell_type":"pwsh",` +
				`"status":"online","platform":"windows","last_seen_at":"2026-12-10T07:00:00Z"}` +
				`]`))
		case r.URL.Path == "/api/nodes/"+execNodeUUID+"/exec" && r.Method == "POST":
			require.NoError(t, json.NewDecoder(r.Body).Decode(&gotExecBody))
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(202)
			_, _ = w.Write([]byte(`{"sessionId":"s-exec","token":"ct","websocketUrl":"/api/session/s-exec?token=ct"}`))
		case r.URL.Path == "/api/session/s-exec":
			c, err := websocket.Accept(w, r, nil)
			if err != nil {
				return
			}
			go func() {
				ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				defer c.CloseNow()
				_ = c.Write(ctx, websocket.MessageBinary, append([]byte{frameStdout}, "hello-out\n"...))
				_ = c.Write(ctx, websocket.MessageBinary, append([]byte{frameStderr}, "warn-err\n"...))
				zero := 0
				_ = c.Write(ctx, websocket.MessageText,
					[]byte(`{"type":"EXEC_RESULT","payload":`+mustJSONStr(proto.ExecResult{
						ExitCode:   &zero,
						TimedOut:   false,
						DurationMs: 42,
						Truncated:  true,
					})+`}`))
				_ = c.Close(websocket.StatusNormalClosure, "")
			}()
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	h := startMCPHarness(t, NewClient(srv.URL, "tk"))

	// xnc_list_nodes（带 cluster 过滤）
	resp := h.call(1, "tools/call", map[string]any{
		"name":      "xnc_list_nodes",
		"arguments": map[string]any{"cluster": "prod"},
	})
	tr, text := decodeToolResult(t, resp)
	assert.False(t, tr.IsError)
	assert.Equal(t, "prod", gotClusterFilter)

	var nodes []mcpNodeSummary
	require.NoError(t, json.Unmarshal([]byte(text), &nodes))
	require.Len(t, nodes, 1)
	assert.Equal(t, execNodeUUID, nodes[0].ID)
	assert.Equal(t, "win-01", nodes[0].Name)
	assert.Equal(t, "windows", nodes[0].Platform)
	assert.Equal(t, "0.10.42", nodes[0].AgentVersion)

	// xnc_exec
	execResp := h.call(2, "tools/call", map[string]any{
		"name": "xnc_exec",
		"arguments": map[string]any{
			"node":    "win-01",
			"command": "whoami",
			"shell":   "pwsh",
			"cwd":     `C:\work`,
			"timeout": 60,
			"system":  true,
		},
	})
	tr2, text2 := decodeToolResult(t, execResp)
	assert.False(t, tr2.IsError)
	assert.Equal(t, "whoami", gotExecBody["command"])
	assert.Equal(t, "pwsh", gotExecBody["shell"])
	assert.Equal(t, `C:\work`, gotExecBody["cwd"])
	assert.Equal(t, float64(60), gotExecBody["timeoutSec"])
	assert.Equal(t, true, gotExecBody["system"])

	var execData struct {
		ExitCode   *int   `json:"exitCode"`
		Stdout     string `json:"stdout"`
		Stderr     string `json:"stderr"`
		DurationMs int64  `json:"durationMs"`
		TimedOut   bool   `json:"timedOut"`
		Truncated  bool   `json:"truncated"`
	}
	require.NoError(t, json.Unmarshal([]byte(text2), &execData))
	require.NotNil(t, execData.ExitCode)
	assert.Equal(t, 0, *execData.ExitCode)
	assert.Equal(t, "hello-out\n", execData.Stdout)
	assert.Equal(t, "warn-err\n", execData.Stderr)
	assert.Equal(t, int64(42), execData.DurationMs)
	assert.False(t, execData.TimedOut)
	assert.True(t, execData.Truncated)
}

func TestMCPFileUploadAndDownload(t *testing.T) {
	// 复用 cmd_file_test.go 的 fakeFileServer 契约验证上传与下载。
	dir := t.TempDir()
	srcPath := filepath.Join(dir, "up.txt")
	payload := []byte("mcp-upload-payload")
	require.NoError(t, os.WriteFile(srcPath, payload, 0o600))

	upSrv := fakeFileServer(t, nil)
	defer upSrv.Close()
	hUp := startMCPHarness(t, NewClient(upSrv.URL, "tk"))

	upResp := hUp.call(1, "tools/call", map[string]any{
		"name": "xnc_upload_file",
		"arguments": map[string]any{
			"node":       "n1",
			"localPath":  srcPath,
			"remotePath": `C:\temp\up.txt`,
		},
	})
	trUp, textUp := decodeToolResult(t, upResp)
	assert.False(t, trUp.IsError)
	assert.Contains(t, textUp, sha256Hex(payload))
	assert.Contains(t, textUp, `"ok":true`)

	dlPayload := []byte("mcp-download-payload")
	dlSrv := fakeFileServer(t, dlPayload)
	defer dlSrv.Close()
	hDl := startMCPHarness(t, NewClient(dlSrv.URL, "tk"))
	dstPath := filepath.Join(dir, "dl.txt")

	dlResp := hDl.call(1, "tools/call", map[string]any{
		"name": "xnc_download_file",
		"arguments": map[string]any{
			"node":       "n1",
			"remotePath": `C:\temp\dl.txt`,
			"localPath":  dstPath,
		},
	})
	trDl, textDl := decodeToolResult(t, dlResp)
	assert.False(t, trDl.IsError)
	assert.Contains(t, textDl, sha256Hex(dlPayload))
	got, err := os.ReadFile(dstPath)
	require.NoError(t, err)
	assert.Equal(t, dlPayload, got)
}

func TestMCPStatefulCUSnapshotAndAct(t *testing.T) {
	var openCount atomic.Int32
	var mu sync.Mutex
	var openGlobalInputs []bool
	var gotActs []proto.CuAct

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/nodes" && r.Method == "GET":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(execNodesJSON))
		case r.URL.Path == "/api/nodes/"+execNodeUUID+"/computer-use" && r.Method == "POST":
			var req struct {
				Budget      int  `json:"budget"`
				GlobalInput bool `json:"globalInput"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			id := openCount.Add(1)
			mu.Lock()
			openGlobalInputs = append(openGlobalInputs, req.GlobalInput)
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(202)
			_, _ = w.Write([]byte(`{"sessionId":"cu-` + strconv.Itoa(int(id)) + `","token":"ct",` +
				`"websocketUrl":"/api/session/cu-` + strconv.Itoa(int(id)) + `?token=ct"}`))
		case strings.HasPrefix(r.URL.Path, "/api/session/cu-"):
			c, err := websocket.Accept(w, r, nil)
			if err != nil {
				return
			}
			go func() {
				ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
				defer cancel()
				defer c.CloseNow()
				var seq uint32
				for {
					typ, data, err := c.Read(ctx)
					if err != nil {
						return
					}
					if typ != websocket.MessageText {
						continue
					}
					var f proto.CuFrame
					if json.Unmarshal(data, &f) != nil {
						continue
					}
					switch f.Type {
					case proto.CuTypeSnapshot:
						seq++
						var snap proto.CuSnapshot
						_ = json.Unmarshal(f.Payload, &snap)
						tree := proto.CuTree{
							Seq: seq,
							Apps: []proto.CuApp{
								{
									Pid:   100,
									Name:  "notepad.exe",
									Title: "Untitled - Notepad",
									Root: &proto.CuElement{
										Ref:  "e1",
										Role: "Edit",
										Name: "Text Editor",
									},
								},
							},
						}
						if snap.Scope == "apps" {
							tree.Apps[0].Root = nil
						}
						rf, _ := proto.NewCuFrame(proto.CuTypeTree, tree)
						b, _ := json.Marshal(rf)
						_ = c.Write(ctx, websocket.MessageText, b)
					case proto.CuTypeAct:
						var act proto.CuAct
						_ = json.Unmarshal(f.Payload, &act)
						mu.Lock()
						gotActs = append(gotActs, act)
						mu.Unlock()
						res := proto.CuResult{
							Ref:    act.Ref,
							Action: act.Action,
							Ok:     act.Ref == "e1",
						}
						if !res.Ok {
							res.Code = proto.CuCodeNotFound
							res.Detail = "ref not found"
						}
						rf, _ := proto.NewCuFrame(proto.CuTypeResult, res)
						b, _ := json.Marshal(rf)
						_ = c.Write(ctx, websocket.MessageText, b)
					}
				}
			}()
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	h := startMCPHarness(t, NewClient(srv.URL, "tk"))

	// 1. 未 snapshot 直接 act → 返回明确错误提示先调 xnc_cu_snapshot。
	noSessResp := h.call(1, "tools/call", map[string]any{
		"name": "xnc_cu_act",
		"arguments": map[string]any{
			"node": "n1", "ref": "e1", "action": "click",
		},
	})
	trNoSess, textNoSess := decodeToolResult(t, noSessResp)
	assert.True(t, trNoSess.IsError)
	assert.Contains(t, textNoSess, "xnc_cu_snapshot")

	// 2. xnc_cu_apps（无状态短会话）
	appsResp := h.call(2, "tools/call", map[string]any{
		"name":      "xnc_cu_apps",
		"arguments": map[string]any{"node": "n1"},
	})
	trApps, textApps := decodeToolResult(t, appsResp)
	assert.False(t, trApps.IsError)
	assert.Contains(t, textApps, "notepad.exe")
	assert.Equal(t, int32(1), openCount.Load(), "cu_apps opens one short-lived session")

	// 3. xnc_cu_snapshot（打开池化会话 #2，globalInput=false）
	snapResp := h.call(3, "tools/call", map[string]any{
		"name":      "xnc_cu_snapshot",
		"arguments": map[string]any{"node": "n1", "scope": "all"},
	})
	trSnap, textSnap := decodeToolResult(t, snapResp)
	assert.False(t, trSnap.IsError)
	var tree proto.CuTree
	require.NoError(t, json.Unmarshal([]byte(textSnap), &tree))
	assert.Equal(t, uint32(1), tree.Seq)
	require.Len(t, tree.Apps, 1)
	require.NotNil(t, tree.Apps[0].Root)
	assert.Equal(t, "e1", tree.Apps[0].Root.Ref)
	assert.Equal(t, int32(2), openCount.Load())

	// 4. xnc_cu_act 必须复用同一个池化会话（openCount 仍为 2！）
	actResp := h.call(4, "tools/call", map[string]any{
		"name": "xnc_cu_act",
		"arguments": map[string]any{
			"node":   "n1",
			"ref":    "e1",
			"action": "type_text",
			"text":   "hello xnc",
		},
	})
	trAct, textAct := decodeToolResult(t, actResp)
	assert.False(t, trAct.IsError)
	var actRes proto.CuResult
	require.NoError(t, json.Unmarshal([]byte(textAct), &actRes))
	assert.True(t, actRes.Ok)
	assert.Equal(t, "e1", actRes.Ref)
	assert.Equal(t, int32(2), openCount.Load(), "xnc_cu_act must reuse pooled CU WS session")

	// 5. 同节点 globalInput=true 打开独立池键会话（openCount 变为 3）
	snapGIResp := h.call(5, "tools/call", map[string]any{
		"name": "xnc_cu_snapshot",
		"arguments": map[string]any{
			"node":        "n1",
			"globalInput": true,
		},
	})
	trSnapGI, _ := decodeToolResult(t, snapGIResp)
	assert.False(t, trSnapGI.IsError)
	assert.Equal(t, int32(3), openCount.Load(), "(nodeID, globalInput=true) must use distinct pool key")

	mu.Lock()
	require.Len(t, openGlobalInputs, 3)
	assert.False(t, openGlobalInputs[1])
	assert.True(t, openGlobalInputs[2])
	require.Len(t, gotActs, 1)
	assert.Equal(t, "hello xnc", gotActs[0].Text)
	mu.Unlock()

	// 6. xnc_cu_close 显式关闭该节点全部 2 个池化会话
	closeResp := h.call(6, "tools/call", map[string]any{
		"name":      "xnc_cu_close",
		"arguments": map[string]any{"node": "n1"},
	})
	trClose, textClose := decodeToolResult(t, closeResp)
	assert.False(t, trClose.IsError)
	assert.Contains(t, textClose, `"closed":2`)

	// 关闭后再次 act 必须报无活跃会话错误
	afterCloseResp := h.call(7, "tools/call", map[string]any{
		"name":      "xnc_cu_act",
		"arguments": map[string]any{"node": "n1", "ref": "e1", "action": "click"},
	})
	trAfter, _ := decodeToolResult(t, afterCloseResp)
	assert.True(t, trAfter.IsError)
}

func TestMCPCUIdleReaperClosesSession(t *testing.T) {
	closedCh := make(chan struct{}, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/nodes" && r.Method == "GET":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(execNodesJSON))
		case r.URL.Path == "/api/nodes/"+execNodeUUID+"/computer-use" && r.Method == "POST":
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(202)
			_, _ = w.Write([]byte(`{"sessionId":"cu-idle","token":"ct","websocketUrl":"/api/session/cu-idle?token=ct"}`))
		case r.URL.Path == "/api/session/cu-idle":
			c, err := websocket.Accept(w, r, nil)
			if err != nil {
				return
			}
			go func() {
				defer c.CloseNow()
				for {
					_, _, err := c.Read(context.Background())
					if err != nil {
						select {
						case closedCh <- struct{}{}:
						default:
						}
						return
					}
				}
			}()
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	pool := newCUSessionPool(40*time.Millisecond, io.Discard)
	defer pool.CloseAll()

	cl := NewClient(srv.URL, "tk")
	entry, apiErr := pool.openAndRegister(cl, nodeRef{ID: execNodeUUID, Name: "n1"}, 0, false)
	require.Nil(t, apiErr)
	pool.release(entry, true, false)

	select {
	case <-closedCh:
	case <-time.After(2 * time.Second):
		t.Fatal("idle CU session was not reaped within timeout")
	}
	assert.Nil(t, pool.acquireExisting(cuPoolKey{nodeID: execNodeUUID, globalInput: false}))
}
