// mcp_server.go — JSON-RPC 2.0 stdio 服务端核心（行长上限 + 有界并发分发）。
package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
)

const (
	mcpProtocolVersion = "2024-11-05"
	mcpMaxLineBytes    = 4 << 20 // 4 MiB 单行上限，防止畸形输入耗尽内存
	mcpMaxConcurrent   = 8       // tools/call 最大并发度，避免长耗时 exec 阻塞 ping/list/close

	rpcErrParse          = -32700
	rpcErrInvalidRequest = -32600
	rpcErrMethodNotFound = -32601
	rpcErrInvalidParams  = -32602
	rpcErrInternal       = -32603
)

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

type mcpServer struct {
	getClient func() (*Client, error)
	in        io.Reader
	out       io.Writer
	errOut    io.Writer
	writeMu   sync.Mutex
	cuPool    *cuSessionPool
	sem       chan struct{}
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
		sem:       make(chan struct{}, mcpMaxConcurrent),
	}
}

func (s *mcpServer) Close() {
	if s.cuPool != nil {
		s.cuPool.CloseAll()
	}
}

// Serve 逐行读取 stdin JSON-RPC 2.0 消息（单行 ≤ 4 MiB），tools/call 走有界并发分发。
func (s *mcpServer) Serve(ctx context.Context) error {
	br := bufio.NewReader(s.in)
	var wg sync.WaitGroup
	defer wg.Wait()

	for {
		if ctx.Err() != nil {
			return nil
		}
		line, tooLong, err := readBoundedLine(br, mcpMaxLineBytes)
		if tooLong {
			s.writeResponse(mcpResponse{
				ID: json.RawMessage("null"),
				Error: &mcpRPCError{
					Code:    rpcErrInvalidRequest,
					Message: "request line exceeds maximum length",
				},
			})
			continue
		}
		trimmed := bytes.TrimSpace(line)
		if len(trimmed) > 0 {
			s.dispatchLine(ctx, &wg, trimmed)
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

// readBoundedLine 读取一行并限制最大长度；超长时丢弃至换行符。
func readBoundedLine(br *bufio.Reader, max int) (line []byte, tooLong bool, err error) {
	for {
		frag, rerr := br.ReadSlice('\n')
		if !tooLong {
			if len(line)+len(frag) > max {
				tooLong = true
				line = nil
			} else {
				line = append(line, frag...)
			}
		}
		if !errors.Is(rerr, bufio.ErrBufferFull) {
			return line, tooLong, rerr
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

func (s *mcpServer) dispatchLine(ctx context.Context, wg *sync.WaitGroup, line []byte) {
	var req mcpRequest
	if err := json.Unmarshal(line, &req); err != nil {
		s.writeResponse(mcpResponse{
			ID:    json.RawMessage("null"),
			Error: &mcpRPCError{Code: rpcErrParse, Message: "parse error: " + err.Error()},
		})
		return
	}
	// JSON-RPC 2.0 必须携带 "jsonrpc": "2.0"。
	if req.JSONRPC != "2.0" {
		if len(req.ID) == 0 {
			return
		}
		msg := "missing jsonrpc field (must be \"2.0\")"
		if req.JSONRPC != "" {
			msg = "unsupported jsonrpc version: " + req.JSONRPC
		}
		s.writeResponse(mcpResponse{
			ID:    req.ID,
			Error: &mcpRPCError{Code: rpcErrInvalidRequest, Message: msg},
		})
		return
	}
	if req.Method == "" {
		if len(req.ID) == 0 {
			return
		}
		s.writeResponse(mcpResponse{
			ID:    req.ID,
			Error: &mcpRPCError{Code: rpcErrInvalidRequest, Message: "missing method"},
		})
		return
	}

	isNotification := len(req.ID) == 0
	if req.Method == "notifications/initialized" || strings.HasPrefix(req.Method, "notifications/") {
		if !isNotification {
			s.writeResponse(mcpResponse{
				ID:    req.ID,
				Error: &mcpRPCError{Code: rpcErrInvalidRequest, Message: "notifications must not include an id"},
			})
		}
		return
	}

	if req.Method == "tools/call" {
		wg.Add(1)
		go func(r mcpRequest, notify bool) {
			defer wg.Done()
			select {
			case s.sem <- struct{}{}:
				defer func() { <-s.sem }()
			case <-ctx.Done():
				return
			}
			result, rpcErr := s.handleToolCall(ctx, r.Params)
			if notify {
				return
			}
			s.writeResponse(mcpResponse{ID: r.ID, Result: result, Error: rpcErr})
		}(req, isNotification)
		return
	}

	var result any
	var rpcErr *mcpRPCError
	switch req.Method {
	case "initialize":
		result = map[string]any{
			"protocolVersion": mcpProtocolVersion,
			"capabilities":    map[string]any{"tools": map[string]any{}},
			"serverInfo":      map[string]any{"name": "xnc", "version": cliVersion},
		}
	case "ping":
		result = map[string]any{}
	case "tools/list":
		result = map[string]any{"tools": mcpToolCatalog()}
	default:
		rpcErr = &mcpRPCError{Code: rpcErrMethodNotFound, Message: "method not found: " + req.Method}
	}
	if isNotification {
		return
	}
	s.writeResponse(mcpResponse{ID: req.ID, Result: result, Error: rpcErr})
}

// handleLine 供现有单测直接同步调用。
func (s *mcpServer) handleLine(ctx context.Context, line []byte) {
	var wg sync.WaitGroup
	s.dispatchLine(ctx, &wg, line)
	wg.Wait()
}
