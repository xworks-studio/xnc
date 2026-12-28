// mcp_tools.go — MCP 工具分发与实现（复用 Client.OpenSession / nodeDTO）。
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strings"

	"xnc/proto"
)

func (s *mcpServer) handleToolCall(ctx context.Context, rawParams json.RawMessage) (any, *mcpRPCError) {
	var params mcpToolCallParams
	if err := json.Unmarshal(rawParams, &params); err != nil {
		return nil, &mcpRPCError{
			Code:    rpcErrInvalidParams,
			Message: "invalid tools/call params: " + err.Error(),
		}
	}
	if params.Name == "" {
		return nil, &mcpRPCError{Code: rpcErrInvalidParams, Message: "missing tool name"}
	}
	argsRaw := params.Arguments
	if len(bytes.TrimSpace(argsRaw)) == 0 {
		argsRaw = json.RawMessage("{}")
	}
	if !mcpToolExists(params.Name) {
		return nil, &mcpRPCError{Code: rpcErrInvalidParams, Message: "unknown tool: " + params.Name}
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
		return nil, &mcpRPCError{Code: rpcErrInvalidParams, Message: "unknown tool: " + params.Name}
	}
}

func mcpToolJSON(v any, isError bool) mcpToolResult {
	b, err := json.Marshal(v)
	if err != nil {
		return mcpToolErrorText("marshal tool result: " + err.Error())
	}
	return mcpToolResult{Content: []mcpContent{{Type: "text", Text: string(b)}}, IsError: isError}
}

func mcpToolErrorText(msg string) mcpToolResult {
	return mcpToolJSON(map[string]any{"error": msg}, true)
}

func mcpToolAPIError(e *proto.APIError) mcpToolResult {
	return mcpToolJSON(map[string]any{"error": map[string]any{"code": e.Code, "message": e.Message}}, true)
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
	return mcpToolJSON(nodes, false)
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
	body := map[string]any{"timeoutSec": timeout, "shell": shell, "system": args.System}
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
		"exitCode": out.exitCode, "stdout": out.stdout.String(), "stderr": out.stderr.String(),
		"durationMs": out.duration, "timedOut": out.timedOut, "truncated": out.truncated,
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
	ws, apiErr := cl.OpenSession(ref.ID, "computer-use", map[string]any{})
	if apiErr != nil {
		return mcpToolAPIError(apiErr)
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
		Scope: scope, Pid: args.Pid, Budget: args.Budget,
	})
	if err != nil {
		return mcpToolErrorText("build snapshot frame: " + err.Error())
	}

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
				continue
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
	switch args.Action {
	case "click", "type_text", "press_key":
	default:
		return mcpToolErrorText("action must be click, type_text, or press_key")
	}
	if args.Method != "" && args.Method != "auto" && args.Method != "global" {
		return mcpToolErrorText("method must be auto or global")
	}
	if args.Clicks != 0 && (args.Clicks < 1 || args.Clicks > 3) {
		return mcpToolErrorText("clicks must be 1-3")
	}
	ref, e := resolveNode(cl, args.Node)
	if e != nil {
		return mcpToolAPIError(e)
	}

	entry, hasSnapshot := s.cuPool.acquireActiveForAct(ref.ID, args.Method)
	if entry == nil || !hasSnapshot {
		if entry != nil {
			s.cuPool.release(entry, false, false)
		}
		return mcpToolErrorText(fmt.Sprintf(
			"no active computer-use session with snapshot for node %q; call xnc_cu_snapshot first to obtain valid element refs",
			args.Node))
	}

	af, err := proto.NewCuFrame(proto.CuTypeAct, proto.CuAct{
		Ref: args.Ref, Action: args.Action, Text: args.Text, Key: args.Key,
		Method: args.Method, Clicks: args.Clicks,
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
		label = ref.Label()
	}
	closed := s.cuPool.closeNode(targetID)
	if closed == 0 && targetID != args.Node {
		closed = s.cuPool.closeNode(args.Node)
	}
	return mcpToolJSON(map[string]any{"node": label, "closed": closed}, false)
}
