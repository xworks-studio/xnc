// cmd_mcp.go — `xnc mcp`：原生 MCP（Model Context Protocol）JSON-RPC 2.0
// stdio 服务端，零新增外部依赖，复用既有 CLI REST/WS 协议与 CU 会话。
//
// 传输契约：
//   - stdin / stdout 严格按换行分隔单行 JSON-RPC 2.0 消息；
//   - 所有诊断与运行日志仅输出到 stderr，绝不污染 stdout；
//   - 内部维护按 (nodeID, globalInput) 分键的有状态 Computer-Use 会话池，
//     跨 xnc_cu_snapshot / xnc_cu_act 复用同一 WS 会话保证 ref 有效，
//     空闲超时、报错或 MCP 退出时自动清理。
package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/spf13/cobra"

	"xnc/proto"
)

const (
	mcpProtocolVersion = "2024-11-05"
	mcpCUIdleDefault   = 5 * time.Minute
	mcpCUCallTimeout   = 60 * time.Second

	// 标准 JSON-RPC 2.0 错误码。
	rpcErrParse          = -32700
	rpcErrInvalidRequest = -32600
	rpcErrMethodNotFound = -32601
	rpcErrInvalidParams  = -32602
	rpcErrInternal       = -32603
)

func newMCPCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "mcp",
		Short: "Run an MCP (Model Context Protocol) JSON-RPC 2.0 server over stdio",
		Long: `Run XNC as a native Model Context Protocol (MCP) server over stdio.

Communicates using newline-delimited JSON-RPC 2.0 on stdin/stdout (all
diagnostics go to stderr). Maintains a stateful Computer-Use session pool so
AI agents can call xnc_cu_snapshot followed by xnc_cu_act with valid refs.

Example MCP client configuration:
  {
    "mcpServers": {
      "xnc": {
        "command": "xnc",
        "args": ["mcp"]
      }
    }
  }`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			// 允许无 token 启动（initialize / tools/list 仍可用），工具调用时
			// 若仍无 token 再动态重读配置并返回清晰错误。
			srv := newMCPServer(func() (*Client, error) {
				cl, usage := dial(cmd, true)
				if usage != "" {
					return nil, errors.New(usage)
				}
				return cl, nil
			}, os.Stdin, os.Stdout, os.Stderr)
			defer srv.Close()
			return srv.Serve(cmd.Context())
		},
	}
	return cmd
}

// ---- JSON-RPC 2.0 与 MCP 帧结构 ----

type mcpRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type mcpResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *mcpRPCError    `json:"error,omitempty"`
}

type mcpRPCError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Data    any    `json:"data,omitempty"`
}

type mcpToolDef struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	InputSchema map[string]any `json:"inputSchema"`
}

type mcpToolCallParams struct {
	Name      string          `json:"name"`
	Arguments json.RawMessage `json:"arguments,omitempty"`
}

type mcpContent struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

type mcpToolResult struct {
	Content []mcpContent `json:"content"`
	IsError bool         `json:"isError,omitempty"`
}

// ---- 有状态 Computer-Use 会话池 ----

// cuPoolKey 以 (nodeID, globalInput) 为池键：不同输入门禁模式的会话互不混用。
type cuPoolKey struct {
	nodeID      string
	globalInput bool
}

type cuPoolEntry struct {
	key         cuPoolKey
	nodeLabel   string
	ws          *websocket.Conn
	cu          *cuClient
	budget      int
	hasSnapshot bool
	lastUsed    time.Time
	inFlight    int
	opMu        sync.Mutex // 串行化同一 WS 上的 CU 请求/响应
}

// cuSessionPool 管理跨 MCP tool 调用复用的 CU WS 会话。
type cuSessionPool struct {
	mu          sync.Mutex
	sessions    map[cuPoolKey]*cuPoolEntry
	activeKey   map[string]cuPoolKey // nodeID -> 最近一次 snapshot 使用的键
	idleTimeout time.Duration
	errOut      io.Writer
	stopCh      chan struct{}
	stopOnce    sync.Once
}

func newCUSessionPool(idleTimeout time.Duration, errOut io.Writer) *cuSessionPool {
	if idleTimeout <= 0 {
		idleTimeout = mcpCUIdleDefault
	}
	p := &cuSessionPool{
		sessions:    make(map[cuPoolKey]*cuPoolEntry),
		activeKey:   make(map[string]cuPoolKey),
		idleTimeout: idleTimeout,
		errOut:      errOut,
		stopCh:      make(chan struct{}),
	}
	go p.reapLoop()
	return p
}

// reapLoop 定期清理空闲超时的 CU 会话（仅清理无在途请求的会话）。
func (p *cuSessionPool) reapLoop() {
	interval := p.idleTimeout / 2
	if interval > 30*time.Second {
		interval = 30 * time.Second
	}
	if interval < 10*time.Millisecond {
		interval = 10 * time.Millisecond
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-p.stopCh:
			return
		case <-ticker.C:
			p.reapIdle()
		}
	}
}

func (p *cuSessionPool) reapIdle() {
	now := time.Now()
	var expired []*cuPoolEntry
	p.mu.Lock()
	for k, e := range p.sessions {
		if e.inFlight == 0 && now.Sub(e.lastUsed) >= p.idleTimeout {
			delete(p.sessions, k)
			if ak, ok := p.activeKey[k.nodeID]; ok && ak == k {
				delete(p.activeKey, k.nodeID)
			}
			expired = append(expired, e)
		}
	}
	p.mu.Unlock()
	for _, e := range expired {
		_ = e.ws.CloseNow()
		if p.errOut != nil {
			fmt.Fprintf(p.errOut, "xnc mcp: closed idle CU session for node %s (globalInput=%v)\n",
				e.key.nodeID, e.key.globalInput)
		}
	}
}

// acquireExisting 查找已存在的会话并增加 inFlight 引用计数。
func (p *cuSessionPool) acquireExisting(key cuPoolKey) *cuPoolEntry {
	p.mu.Lock()
	defer p.mu.Unlock()
	e, ok := p.sessions[key]
	if !ok {
		return nil
	}
	e.inFlight++
	e.lastUsed = time.Now()
	return e
}

// acquireActiveForAct 查找节点当前活跃会话（优先匹配 method=="global" 对应的
// globalInput=true 会话，否则取最近一次 snapshot 的会话）。
func (p *cuSessionPool) acquireActiveForAct(nodeID, method string) *cuPoolEntry {
	p.mu.Lock()
	defer p.mu.Unlock()
	if method == "global" {
		if e, ok := p.sessions[cuPoolKey{nodeID: nodeID, globalInput: true}]; ok {
			e.inFlight++
			e.lastUsed = time.Now()
			return e
		}
	}
	if ak, ok := p.activeKey[nodeID]; ok {
		if e, exists := p.sessions[ak]; exists {
			e.inFlight++
			e.lastUsed = time.Now()
			return e
		}
	}
	// 兜底查找该节点的任意现存会话
	for _, gi := range []bool{false, true} {
		if e, ok := p.sessions[cuPoolKey{nodeID: nodeID, globalInput: gi}]; ok {
			e.inFlight++
			e.lastUsed = time.Now()
			return e
		}
	}
	return nil
}

// openAndRegister 新建 CU WS 会话并登记到池中（返回时 inFlight 已为 1）。
func (p *cuSessionPool) openAndRegister(cl *Client, ref nodeRef, budget int, globalInput bool) (*cuPoolEntry, *proto.APIError) {
	body := map[string]any{}
	if budget > 0 {
		body["budget"] = budget
	}
	if globalInput {
		body["globalInput"] = true
	}
	var created struct {
		SessionID    string `json:"sessionId"`
		Token        string `json:"token"`
		WebsocketURL string `json:"websocketUrl"`
	}
	if e := cl.Do("POST", "/api/nodes/"+url.PathEscape(ref.ID)+"/computer-use", body, &created); e != nil {
		return nil, e
	}
	ws, err := dialSession(cl.Base, created.WebsocketURL)
	if err != nil {
		return nil, proto.Err(0, "NETWORK", err.Error())
	}
	label := ref.Name
	if label == "" {
		label = ref.ID
	}
	key := cuPoolKey{nodeID: ref.ID, globalInput: globalInput}
	entry := &cuPoolEntry{
		key:       key,
		nodeLabel: label,
		ws:        ws,
		cu:        &cuClient{ws: ws},
		budget:    budget,
		lastUsed:  time.Now(),
		inFlight:  1,
	}

	var replaced *cuPoolEntry
	p.mu.Lock()
	if old, ok := p.sessions[key]; ok {
		replaced = old
	}
	p.sessions[key] = entry
	p.activeKey[ref.ID] = key
	p.mu.Unlock()

	if replaced != nil {
		_ = replaced.ws.CloseNow()
	}
	return entry, nil
}

// release 归还一次在途请求；evict=true 时立即移出池并关闭连接。
func (p *cuSessionPool) release(e *cuPoolEntry, markSnapshot, evict bool) {
	p.mu.Lock()
	if e.inFlight > 0 {
		e.inFlight--
	}
	e.lastUsed = time.Now()
	if markSnapshot {
		e.hasSnapshot = true
		p.activeKey[e.key.nodeID] = e.key
	}
	if evict {
		if cur, ok := p.sessions[e.key]; ok && cur == e {
			delete(p.sessions, e.key)
		}
		if ak, ok := p.activeKey[e.key.nodeID]; ok && ak == e.key {
			delete(p.activeKey, e.key.nodeID)
		}
	}
	p.mu.Unlock()
	if evict {
		_ = e.ws.CloseNow()
	}
}

// closeNode 关闭并移出指定节点的全部池化 CU 会话，返回关闭数量。
func (p *cuSessionPool) closeNode(nodeID string) int {
	var toClose []*cuPoolEntry
	p.mu.Lock()
	for k, e := range p.sessions {
		if k.nodeID == nodeID || e.nodeLabel == nodeID {
			delete(p.sessions, k)
			toClose = append(toClose, e)
		}
	}
	delete(p.activeKey, nodeID)
	for _, e := range toClose {
		delete(p.activeKey, e.key.nodeID)
	}
	p.mu.Unlock()
	for _, e := range toClose {
		_ = e.ws.CloseNow()
	}
	return len(toClose)
}

// CloseAll 停止空闲清理协程并关闭全部池化 CU 会话。
func (p *cuSessionPool) CloseAll() {
	p.stopOnce.Do(func() {
		close(p.stopCh)
	})
	var all []*cuPoolEntry
	p.mu.Lock()
	for k, e := range p.sessions {
		delete(p.sessions, k)
		all = append(all, e)
	}
	clear(p.activeKey)
	p.mu.Unlock()
	for _, e := range all {
		_ = e.ws.CloseNow()
	}
}

// ---- MCP Server 核心实现 ----

type mcpServer struct {
	getClient func() (*Client, error)
	in        io.Reader
	out       io.Writer
	errOut    io.Writer
	writeMu   sync.Mutex
	cuPool    *cuSessionPool
}

func newMCPServer(getClient func() (*Client, error), in io.Reader, out, errOut io.Writer) *mcpServer {
	if errOut == nil {
		errOut = io.Discard
	}
	return &mcpServer{
		getClient: getClient,
		in:        in,
		out:       out,
		errOut:    errOut,
		cuPool:    newCUSessionPool(mcpCUIdleDefault, errOut),
	}
}

func (s *mcpServer) Close() {
	if s.cuPool != nil {
		s.cuPool.CloseAll()
	}
}

// Serve 逐行读取 stdin JSON-RPC 2.0 消息并分发处理，EOF 或 ctx 取消后退出。
func (s *mcpServer) Serve(ctx context.Context) error {
	br := bufio.NewReader(s.in)
	for {
		if ctx.Err() != nil {
			return nil
		}
		line, err := br.ReadBytes('\n')
		if len(bytes.TrimSpace(line)) > 0 {
			s.handleLine(ctx, bytes.TrimSpace(line))
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			fmt.Fprintf(s.errOut, "xnc mcp: read stdin error: %v\n", err)
			return err
		}
	}
}

func (s *mcpServer) writeResponse(resp mcpResponse) {
	resp.JSONRPC = "2.0"
	if len(resp.ID) == 0 {
		resp.ID = json.RawMessage("null")
	}
	b, err := json.Marshal(resp)
	if err != nil {
		fmt.Fprintf(s.errOut, "xnc mcp: marshal response failed: %v\n", err)
		return
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	_, _ = s.out.Write(append(b, '\n'))
}

func (s *mcpServer) handleLine(ctx context.Context, line []byte) {
	var req mcpRequest
	if err := json.Unmarshal(line, &req); err != nil {
		s.writeResponse(mcpResponse{
			ID: json.RawMessage("null"),
			Error: &mcpRPCError{
				Code:    rpcErrParse,
				Message: "parse error: " + err.Error(),
			},
		})
		return
	}
	if req.JSONRPC != "" && req.JSONRPC != "2.0" {
		if len(req.ID) == 0 {
			return
		}
		s.writeResponse(mcpResponse{
			ID: req.ID,
			Error: &mcpRPCError{
				Code:    rpcErrInvalidRequest,
				Message: "unsupported jsonrpc version: " + req.JSONRPC,
			},
		})
		return
	}
	if req.Method == "" {
		if len(req.ID) == 0 {
			return
		}
		s.writeResponse(mcpResponse{
			ID: req.ID,
			Error: &mcpRPCError{
				Code:    rpcErrInvalidRequest,
				Message: "missing method",
			},
		})
		return
	}

	// JSON-RPC 通知（无 id）或明确的通知方法不返回响应。
	isNotification := len(req.ID) == 0
	if req.Method == "notifications/initialized" || strings.HasPrefix(req.Method, "notifications/") {
		return
	}

	var result any
	var rpcErr *mcpRPCError

	switch req.Method {
	case "initialize":
		result = map[string]any{
			"protocolVersion": mcpProtocolVersion,
			"capabilities": map[string]any{
				"tools": map[string]any{},
			},
			"serverInfo": map[string]any{
				"name":    "xnc",
				"version": cliVersion,
			},
		}
	case "ping":
		result = map[string]any{}
	case "tools/list":
		result = map[string]any{
			"tools": mcpToolCatalog(),
		}
	case "tools/call":
		result, rpcErr = s.handleToolCall(ctx, req.Params)
	default:
		rpcErr = &mcpRPCError{
			Code:    rpcErrMethodNotFound,
			Message: "method not found: " + req.Method,
		}
	}

	if isNotification {
		return
	}
	s.writeResponse(mcpResponse{
		ID:     req.ID,
		Result: result,
		Error:  rpcErr,
	})
}

func (s *mcpServer) handleToolCall(ctx context.Context, rawParams json.RawMessage) (any, *mcpRPCError) {
	var params mcpToolCallParams
	if err := json.Unmarshal(rawParams, &params); err != nil {
		return nil, &mcpRPCError{
			Code:    rpcErrInvalidParams,
			Message: "invalid tools/call params: " + err.Error(),
		}
	}
	if params.Name == "" {
		return nil, &mcpRPCError{
			Code:    rpcErrInvalidParams,
			Message: "missing tool name",
		}
	}
	argsRaw := params.Arguments
	if len(bytes.TrimSpace(argsRaw)) == 0 {
		argsRaw = json.RawMessage("{}")
	}

	// 先校验工具名是否存在，避免未知工具先报鉴权错。
	if !mcpToolExists(params.Name) {
		return nil, &mcpRPCError{
			Code:    rpcErrInvalidParams,
			Message: "unknown tool: " + params.Name,
		}
	}

	cl, err := s.getClient()
	if err != nil {
		return mcpToolErrorText("authentication required: " + err.Error()), nil
	}

	switch params.Name {
	case "xnc_list_nodes":
		return s.toolListNodes(cl, argsRaw), nil
	case "xnc_exec":
		return s.toolExec(ctx, cl, argsRaw), nil
	case "xnc_upload_file":
		return s.toolUploadFile(ctx, cl, argsRaw), nil
	case "xnc_download_file":
		return s.toolDownloadFile(ctx, cl, argsRaw), nil
	case "xnc_cu_apps":
		return s.toolCUApps(ctx, cl, argsRaw), nil
	case "xnc_cu_snapshot":
		return s.toolCUSnapshot(ctx, cl, argsRaw), nil
	case "xnc_cu_act":
		return s.toolCUAct(ctx, cl, argsRaw), nil
	case "xnc_cu_close":
		return s.toolCUClose(cl, argsRaw), nil
	default:
		return nil, &mcpRPCError{
			Code:    rpcErrInvalidParams,
			Message: "unknown tool: " + params.Name,
		}
	}
}

func mcpToolJSON(v any, isError bool) mcpToolResult {
	b, err := json.Marshal(v)
	if err != nil {
		return mcpToolErrorText("marshal tool result: " + err.Error())
	}
	return mcpToolResult{
		Content: []mcpContent{{Type: "text", Text: string(b)}},
		IsError: isError,
	}
}

func mcpToolErrorText(msg string) mcpToolResult {
	return mcpToolJSON(map[string]any{"error": msg}, true)
}

func mcpToolAPIError(e *proto.APIError) mcpToolResult {
	return mcpToolJSON(map[string]any{
		"error": map[string]any{
			"code":    e.Code,
			"message": e.Message,
		},
	}, true)
}

// ---- 工具实现 ----

type mcpNodeSummary struct {
	ID           string `json:"id"`
	Name         string `json:"name"`
	Cluster      string `json:"cluster"`
	Status       string `json:"status"`
	Platform     string `json:"platform,omitempty"`
	AgentVersion string `json:"agent_version"`
	Hostname     string `json:"hostname"`
	OSVersion    string `json:"os_version"`
}

func (s *mcpServer) toolListNodes(cl *Client, raw json.RawMessage) mcpToolResult {
	var args struct {
		Cluster string `json:"cluster"`
	}
	if err := json.Unmarshal(raw, &args); err != nil {
		return mcpToolErrorText("invalid arguments: " + err.Error())
	}
	path := "/api/nodes"
	if args.Cluster != "" {
		q := url.Values{}
		q.Set("clusterId", args.Cluster)
		path += "?" + q.Encode()
	}
	nodes, e := fetchNodes(cl, path)
	if e != nil {
		return mcpToolAPIError(e)
	}
	out := make([]mcpNodeSummary, 0, len(nodes))
	for _, n := range nodes {
		out = append(out, mcpNodeSummary{
			ID:           n.ID,
			Name:         n.Name,
			Cluster:      n.Cluster,
			Status:       n.Status,
			Platform:     n.Platform,
			AgentVersion: n.AgentVersion,
			Hostname:     n.Hostname,
			OSVersion:    n.OSVersion,
		})
	}
	return mcpToolJSON(out, false)
}

func (s *mcpServer) toolExec(ctx context.Context, cl *Client, raw json.RawMessage) mcpToolResult {
	var args struct {
		Node    string `json:"node"`
		Command string `json:"command"`
		Script  string `json:"script"`
		Shell   string `json:"shell"`
		Cwd     string `json:"cwd"`
		Timeout int    `json:"timeout"`
		System  bool   `json:"system"`
	}
	if err := json.Unmarshal(raw, &args); err != nil {
		return mcpToolErrorText("invalid arguments: " + err.Error())
	}
	if strings.TrimSpace(args.Node) == "" {
		return mcpToolErrorText("node is required")
	}
	if args.Command == "" && args.Script == "" {
		return mcpToolErrorText("either command or script is required")
	}
	if args.Command != "" && args.Script != "" {
		return mcpToolErrorText("provide only one of command or script")
	}
	if len(args.Script) > execScriptMax {
		return mcpToolErrorText("script exceeds 256KB; upload the script and run it via command")
	}
	timeout := args.Timeout
	if timeout == 0 {
		timeout = execTimeoutDefault
	}
	if timeout < 1 || timeout > execTimeoutMax {
		return mcpToolErrorText("timeout must be 1-86400 seconds")
	}
	shell := args.Shell
	if shell == "" {
		shell = "auto"
	}
	switch shell {
	case "auto", "bash", "sh", "zsh", "pwsh", "powershell", "cmd":
	default:
		return mcpToolErrorText("shell must be auto, bash, sh, zsh, pwsh, powershell, or cmd")
	}

	ref, e := resolveNode(cl, args.Node)
	if e != nil {
		return mcpToolAPIError(e)
	}
	body := map[string]any{
		"timeoutSec": timeout,
		"shell":      shell,
		"system":     args.System,
	}
	if args.Command != "" {
		body["command"] = args.Command
	}
	if args.Script != "" {
		body["script"] = args.Script
	}
	if args.Cwd != "" {
		body["cwd"] = args.Cwd
	}

	out, apiErr := execOnNode(ctx, cl, ref, body, nil, nil)
	if apiErr != nil {
		return mcpToolAPIError(apiErr)
	}
	if !out.gotResult {
		return mcpToolAPIError(proto.Err(0, "NETWORK", "session ended without result"))
	}

	resp := map[string]any{
		"exitCode":   out.exitCode,
		"stdout":     out.stdout.String(),
		"stderr":     out.stderr.String(),
		"durationMs": out.duration,
		"timedOut":   out.timedOut,
		"truncated":  out.truncated,
	}
	isErr := false
	if out.code != "" {
		resp["code"] = out.code
		isErr = true
	}
	return mcpToolJSON(resp, isErr)
}

func (s *mcpServer) toolUploadFile(ctx context.Context, cl *Client, raw json.RawMessage) mcpToolResult {
	var args struct {
		Node       string `json:"node"`
		LocalPath  string `json:"localPath"`
		RemotePath string `json:"remotePath"`
	}
	if err := json.Unmarshal(raw, &args); err != nil {
		return mcpToolErrorText("invalid arguments: " + err.Error())
	}
	if args.Node == "" || args.LocalPath == "" || args.RemotePath == "" {
		return mcpToolErrorText("node, localPath, and remotePath are required")
	}
	ref, e := resolveNode(cl, args.Node)
	if e != nil {
		return mcpToolAPIError(e)
	}
	res, apiErr := transferFile(ctx, cl, ref, "upload", args.LocalPath, args.RemotePath, nil, nil)
	if apiErr != nil {
		return mcpToolAPIError(apiErr)
	}
	return mcpToolJSON(res, false)
}

func (s *mcpServer) toolDownloadFile(ctx context.Context, cl *Client, raw json.RawMessage) mcpToolResult {
	var args struct {
		Node       string `json:"node"`
		RemotePath string `json:"remotePath"`
		LocalPath  string `json:"localPath"`
	}
	if err := json.Unmarshal(raw, &args); err != nil {
		return mcpToolErrorText("invalid arguments: " + err.Error())
	}
	if args.Node == "" || args.RemotePath == "" || args.LocalPath == "" {
		return mcpToolErrorText("node, remotePath, and localPath are required")
	}
	ref, e := resolveNode(cl, args.Node)
	if e != nil {
		return mcpToolAPIError(e)
	}
	res, apiErr := transferFile(ctx, cl, ref, "download", args.LocalPath, args.RemotePath, nil, nil)
	if apiErr != nil {
		return mcpToolAPIError(apiErr)
	}
	return mcpToolJSON(res, false)
}

func (s *mcpServer) toolCUApps(ctx context.Context, cl *Client, raw json.RawMessage) mcpToolResult {
	var args struct {
		Node string `json:"node"`
	}
	if err := json.Unmarshal(raw, &args); err != nil {
		return mcpToolErrorText("invalid arguments: " + err.Error())
	}
	if strings.TrimSpace(args.Node) == "" {
		return mcpToolErrorText("node is required")
	}
	ref, e := resolveNode(cl, args.Node)
	if e != nil {
		return mcpToolAPIError(e)
	}
	var created struct {
		SessionID    string `json:"sessionId"`
		Token        string `json:"token"`
		WebsocketURL string `json:"websocketUrl"`
	}
	if e := cl.Do("POST", "/api/nodes/"+url.PathEscape(ref.ID)+"/computer-use", map[string]any{}, &created); e != nil {
		return mcpToolAPIError(e)
	}
	ws, err := dialSession(cl.Base, created.WebsocketURL)
	if err != nil {
		return mcpToolAPIError(proto.Err(0, "NETWORK", err.Error()))
	}
	defer ws.CloseNow()

	cu := &cuClient{ws: ws}
	cctx, cancel := context.WithTimeout(ctx, mcpCUCallTimeout)
	defer cancel()
	sf, err := proto.NewCuFrame(proto.CuTypeSnapshot, proto.CuSnapshot{Scope: "apps"})
	if err == nil {
		err = cu.send(cctx, sf)
	}
	if err != nil {
		return mcpToolAPIError(proto.Err(0, "NETWORK", err.Error()))
	}
	f, apiErr := cu.recv(cctx)
	if apiErr != nil {
		return mcpToolAPIError(apiErr)
	}
	if f.Type != proto.CuTypeTree {
		return mcpToolAPIError(proto.Err(0, "PROTOCOL", "unexpected frame type "+f.Type))
	}
	var tree proto.CuTree
	if err := json.Unmarshal(f.Payload, &tree); err != nil {
		return mcpToolAPIError(proto.Err(0, "PROTOCOL", "bad tree: "+err.Error()))
	}
	return mcpToolJSON(tree, false)
}

func (s *mcpServer) toolCUSnapshot(ctx context.Context, cl *Client, raw json.RawMessage) mcpToolResult {
	var args struct {
		Node        string `json:"node"`
		Scope       string `json:"scope"`
		Pid         uint32 `json:"pid"`
		Budget      int    `json:"budget"`
		GlobalInput bool   `json:"globalInput"`
	}
	if err := json.Unmarshal(raw, &args); err != nil {
		return mcpToolErrorText("invalid arguments: " + err.Error())
	}
	if strings.TrimSpace(args.Node) == "" {
		return mcpToolErrorText("node is required")
	}
	scope := args.Scope
	if scope == "" {
		scope = "all"
	}
	if scope != "all" && scope != "apps" {
		return mcpToolErrorText("scope must be \"all\" or \"apps\"")
	}
	ref, e := resolveNode(cl, args.Node)
	if e != nil {
		return mcpToolAPIError(e)
	}

	key := cuPoolKey{nodeID: ref.ID, globalInput: args.GlobalInput}
	sf, err := proto.NewCuFrame(proto.CuTypeSnapshot, proto.CuSnapshot{
		Scope:  scope,
		Pid:    args.Pid,
		Budget: args.Budget,
	})
	if err != nil {
		return mcpToolErrorText("build snapshot frame: " + err.Error())
	}

	// 若池中已有会话则复用；若复用时远端已断开（NETWORK），自动重连一次。
	for attempt := 0; attempt < 2; attempt++ {
		reused := false
		entry := s.cuPool.acquireExisting(key)
		if entry != nil {
			reused = true
		} else {
			var openErr *proto.APIError
			entry, openErr = s.cuPool.openAndRegister(cl, ref, args.Budget, args.GlobalInput)
			if openErr != nil {
				return mcpToolAPIError(openErr)
			}
		}

		cctx, cancel := context.WithTimeout(ctx, mcpCUCallTimeout)
		entry.opMu.Lock()
		serr := entry.cu.send(cctx, sf)
		var resp *proto.CuFrame
		var apiErr *proto.APIError
		if serr != nil {
			apiErr = proto.Err(0, "NETWORK", serr.Error())
		} else {
			resp, apiErr = entry.cu.recv(cctx)
		}
		entry.opMu.Unlock()
		cancel()

		if apiErr != nil {
			s.cuPool.release(entry, false, true)
			if reused && apiErr.Code == "NETWORK" && attempt == 0 {
				continue // 旧连接可能已被对端空闲关闭，重开会话重试一次
			}
			return mcpToolAPIError(apiErr)
		}
		if resp.Type != proto.CuTypeTree {
			s.cuPool.release(entry, false, true)
			return mcpToolAPIError(proto.Err(0, "PROTOCOL", "unexpected frame type "+resp.Type))
		}
		var tree proto.CuTree
		if err := json.Unmarshal(resp.Payload, &tree); err != nil {
			s.cuPool.release(entry, false, true)
			return mcpToolAPIError(proto.Err(0, "PROTOCOL", "bad tree: "+err.Error()))
		}
		s.cuPool.release(entry, true, false)
		return mcpToolJSON(tree, false)
	}

	return mcpToolErrorText("failed to capture computer-use snapshot")
}

func (s *mcpServer) toolCUAct(ctx context.Context, cl *Client, raw json.RawMessage) mcpToolResult {
	var args struct {
		Node   string `json:"node"`
		Ref    string `json:"ref"`
		Action string `json:"action"`
		Text   string `json:"text"`
		Key    string `json:"key"`
		Method string `json:"method"`
		Clicks int    `json:"clicks"`
	}
	if err := json.Unmarshal(raw, &args); err != nil {
		return mcpToolErrorText("invalid arguments: " + err.Error())
	}
	if strings.TrimSpace(args.Node) == "" {
		return mcpToolErrorText("node is required")
	}
	if strings.TrimSpace(args.Ref) == "" {
		return mcpToolErrorText("ref is required")
	}
	if strings.TrimSpace(args.Action) == "" {
		return mcpToolErrorText("action is required")
	}
	ref, e := resolveNode(cl, args.Node)
	if e != nil {
		return mcpToolAPIError(e)
	}

	entry := s.cuPool.acquireActiveForAct(ref.ID, args.Method)
	if entry == nil || !entry.hasSnapshot {
		if entry != nil {
			s.cuPool.release(entry, false, false)
		}
		return mcpToolErrorText(fmt.Sprintf(
			"no active computer-use session with snapshot for node %q; call xnc_cu_snapshot first to obtain valid element refs",
			args.Node))
	}

	af, err := proto.NewCuFrame(proto.CuTypeAct, proto.CuAct{
		Ref:    args.Ref,
		Action: args.Action,
		Text:   args.Text,
		Key:    args.Key,
		Method: args.Method,
		Clicks: args.Clicks,
	})
	if err != nil {
		s.cuPool.release(entry, false, false)
		return mcpToolErrorText("build act frame: " + err.Error())
	}

	cctx, cancel := context.WithTimeout(ctx, mcpCUCallTimeout)
	defer cancel()
	entry.opMu.Lock()
	serr := entry.cu.send(cctx, af)
	var resp *proto.CuFrame
	var apiErr *proto.APIError
	if serr != nil {
		apiErr = proto.Err(0, "NETWORK", serr.Error())
	} else {
		resp, apiErr = entry.cu.recv(cctx)
	}
	entry.opMu.Unlock()

	if apiErr != nil {
		// 会话级错误或断连：移出池，提示调用方重新 snapshot。
		s.cuPool.release(entry, false, true)
		return mcpToolAPIError(apiErr)
	}
	if resp.Type != proto.CuTypeResult {
		s.cuPool.release(entry, false, true)
		return mcpToolAPIError(proto.Err(0, "PROTOCOL", "unexpected frame type "+resp.Type))
	}
	var res proto.CuResult
	if err := json.Unmarshal(resp.Payload, &res); err != nil {
		s.cuPool.release(entry, false, true)
		return mcpToolAPIError(proto.Err(0, "PROTOCOL", "bad result: "+err.Error()))
	}
	s.cuPool.release(entry, false, false)
	return mcpToolJSON(res, !res.Ok)
}

func (s *mcpServer) toolCUClose(cl *Client, raw json.RawMessage) mcpToolResult {
	var args struct {
		Node string `json:"node"`
	}
	if err := json.Unmarshal(raw, &args); err != nil {
		return mcpToolErrorText("invalid arguments: " + err.Error())
	}
	if strings.TrimSpace(args.Node) == "" {
		return mcpToolErrorText("node is required")
	}
	targetID := args.Node
	label := args.Node
	if ref, e := resolveNode(cl, args.Node); e == nil {
		targetID = ref.ID
		if ref.Name != "" {
			label = ref.Name
		}
	}
	closed := s.cuPool.closeNode(targetID)
	if closed == 0 && targetID != args.Node {
		closed = s.cuPool.closeNode(args.Node)
	}
	return mcpToolJSON(map[string]any{
		"node":   label,
		"closed": closed,
	}, false)
}

// ---- 工具目录与 JSON Schema ----

func mcpToolExists(name string) bool {
	for _, t := range mcpToolCatalog() {
		if t.Name == name {
			return true
		}
	}
	return false
}

func mcpToolCatalog() []mcpToolDef {
	return []mcpToolDef{
		{
			Name:        "xnc_list_nodes",
			Description: "List XNC managed nodes (Windows and Linux) with id, name, cluster, status, platform, agent_version, hostname, and os_version.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"cluster": map[string]any{
						"type":        "string",
						"description": "Optional cluster name or UUID to filter nodes.",
					},
				},
				"additionalProperties": false,
			},
		},
		{
			Name:        "xnc_exec",
			Description: "Execute a command or script on an online XNC node. Runs under the console user token by default on Windows (use system=true for owner-only audited SYSTEM token; Linux runs as root).",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"node": map[string]any{
						"type":        "string",
						"description": "Target node name or UUID.",
					},
					"command": map[string]any{
						"type":        "string",
						"description": "Inline command to run (mutually exclusive with script).",
					},
					"script": map[string]any{
						"type":        "string",
						"description": "Inline multi-line script body up to 256KB (mutually exclusive with command).",
					},
					"shell": map[string]any{
						"type":        "string",
						"enum":        []string{"auto", "bash", "sh", "zsh", "pwsh", "powershell", "cmd"},
						"description": "Shell interpreter (default: auto; sh/zsh are Linux-only).",
					},
					"cwd": map[string]any{
						"type":        "string",
						"description": "Working directory on the remote node.",
					},
					"timeout": map[string]any{
						"type":        "integer",
						"minimum":     1,
						"maximum":     execTimeoutMax,
						"description": "Execution timeout in seconds (1-86400, default 300).",
					},
					"system": map[string]any{
						"type":        "boolean",
						"description": "Run with the Windows SYSTEM token (owner-only, audited; default false).",
					},
				},
				"required":             []string{"node"},
				"additionalProperties": false,
			},
		},
		{
			Name:        "xnc_upload_file",
			Description: "Upload a local file to a remote XNC node with SHA-256 verification (max 256MB).",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"node": map[string]any{
						"type":        "string",
						"description": "Target node name or UUID.",
					},
					"localPath": map[string]any{
						"type":        "string",
						"description": "Local source file path.",
					},
					"remotePath": map[string]any{
						"type":        "string",
						"description": "Absolute destination file path on the remote node.",
					},
				},
				"required":             []string{"node", "localPath", "remotePath"},
				"additionalProperties": false,
			},
		},
		{
			Name:        "xnc_download_file",
			Description: "Download a file from a remote XNC node to the local machine with SHA-256 verification.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"node": map[string]any{
						"type":        "string",
						"description": "Target node name or UUID.",
					},
					"remotePath": map[string]any{
						"type":        "string",
						"description": "Absolute source file path on the remote node.",
					},
					"localPath": map[string]any{
						"type":        "string",
						"description": "Local destination file path.",
					},
				},
				"required":             []string{"node", "remotePath", "localPath"},
				"additionalProperties": false,
			},
		},
		{
			Name:        "xnc_cu_apps",
			Description: "List top-level GUI application windows on a Windows node using UI Automation (stateless one-shot).",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"node": map[string]any{
						"type":        "string",
						"description": "Target Windows node name or UUID.",
					},
				},
				"required":             []string{"node"},
				"additionalProperties": false,
			},
		},
		{
			Name:        "xnc_cu_snapshot",
			Description: "Capture a Windows UI Automation element tree snapshot over a stateful pooled session. Returned element refs stay valid for subsequent xnc_cu_act calls on the same node until the next snapshot or xnc_cu_close.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"node": map[string]any{
						"type":        "string",
						"description": "Target Windows node name or UUID.",
					},
					"scope": map[string]any{
						"type":        "string",
						"enum":        []string{"all", "apps"},
						"description": "Snapshot scope: \"all\" (full UIA tree, default) or \"apps\" (top-level windows only).",
					},
					"pid": map[string]any{
						"type":        "integer",
						"minimum":     0,
						"description": "Optional process ID to limit the snapshot to one application.",
					},
					"budget": map[string]any{
						"type":        "integer",
						"minimum":     0,
						"description": "Optional element count budget (0 = engine default 1200).",
					},
					"globalInput": map[string]any{
						"type":        "boolean",
						"description": "Request the SendInput session half-gate (also requires node-side XNC_CU_GLOBAL_INPUT=1).",
					},
				},
				"required":             []string{"node"},
				"additionalProperties": false,
			},
		},
		{
			Name:        "xnc_cu_act",
			Description: "Perform a UI Automation action (click, type_text, press_key) on an element ref returned by xnc_cu_snapshot over the node's active pooled CU session.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"node": map[string]any{
						"type":        "string",
						"description": "Target Windows node name or UUID.",
					},
					"ref": map[string]any{
						"type":        "string",
						"description": "Element ref from the latest xnc_cu_snapshot on this node.",
					},
					"action": map[string]any{
						"type":        "string",
						"enum":        []string{"click", "type_text", "press_key"},
						"description": "Action to perform on the target element.",
					},
					"text": map[string]any{
						"type":        "string",
						"description": "Text to type (for action=\"type_text\").",
					},
					"key": map[string]any{
						"type":        "string",
						"description": "Key name or combo such as \"enter\" or \"ctrl+a\" (for action=\"press_key\").",
					},
					"method": map[string]any{
						"type":        "string",
						"enum":        []string{"auto", "global"},
						"description": "Input method: \"auto\" (non-intrusive UIA/window message, default) or \"global\" (real SendInput, requires double-gate).",
					},
					"clicks": map[string]any{
						"type":        "integer",
						"minimum":     1,
						"maximum":     3,
						"description": "Number of clicks for action=\"click\" (1-3, default 1).",
					},
				},
				"required":             []string{"node", "ref", "action"},
				"additionalProperties": false,
			},
		},
		{
			Name:        "xnc_cu_close",
			Description: "Explicitly close and release any pooled Computer-Use session for a node.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"node": map[string]any{
						"type":        "string",
						"description": "Target node name or UUID.",
					},
				},
				"required":             []string{"node"},
				"additionalProperties": false,
			},
		},
	}
}
