package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"time"

	"github.com/coder/websocket"
	"github.com/spf13/cobra"

	"xnc/proto"
)

// fileMaxBytes mirrors the server's upload cap (fileMaxBytes in the api
// package): rejected locally before any traffic, like exec's timeout check.
const fileMaxBytes = 256 * 1024 * 1024

func newUploadCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:     "upload <node> <local> <remote>",
		Aliases: []string{"put"},
		Short:   "Upload a file to a node (alias: put)",
		Args:    cobra.ExactArgs(3),
		RunE: func(cmd *cobra.Command, args []string) error {
			return runFileTransfer(cmd, args[0], "upload", args[1], args[2])
		},
	}
	addJSONFlag(cmd)
	return cmd
}

func newDownloadCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:     "download <node> <remote> <local>",
		Aliases: []string{"get"},
		Short:   "Download a file from a node (alias: get)",
		Args:    cobra.ExactArgs(3),
		RunE: func(cmd *cobra.Command, args []string) error {
			return runFileTransfer(cmd, args[0], "download", args[2], args[1])
		},
	}
	addJSONFlag(cmd)
	return cmd
}

// fileTransferResult 封装一次上传/下载的最终校验结果，供 CLI 与 MCP 复用。
type fileTransferResult struct {
	Node       string `json:"node"`
	Bytes      int64  `json:"bytes"`
	Sha256     string `json:"sha256"`
	Ok         bool   `json:"ok"`
	DurationMs int64  `json:"durationMs"`
}

// transferFile 执行文件上传/下载会话（SHA-256 强校验），供 CLI 与 MCP 复用。
// onUploadProgress / onDownloadProgress 仅在非 nil 时回调（MCP 模式传 nil 保持静默）。
func transferFile(ctx context.Context, cl *Client, ref nodeRef, direction, local, remote string,
	onUploadProgress func(sent, total int), onDownloadProgress func(received int)) (*fileTransferResult, *proto.APIError) {
	label := ref.Name
	if label == "" {
		label = ref.ID // UUID arg: no name resolution round trip happened
	}

	body := map[string]any{"direction": direction, "path": remote}
	var uploadData []byte
	if direction == "upload" {
		data, err := os.ReadFile(local)
		if err != nil {
			return nil, proto.Err(2, "USAGE", err.Error())
		}
		if len(data) > fileMaxBytes {
			return nil, proto.Err(2, "USAGE", "file exceeds 256MB")
		}
		h := sha256.Sum256(data)
		body["size"] = len(data)
		body["sha256"] = hex.EncodeToString(h[:])
		uploadData = data
	}

	endpoint := "files/upload"
	if direction == "download" {
		endpoint = "files/download"
	}
	var created struct {
		SessionID    string `json:"sessionId"`
		Token        string `json:"token"`
		WebsocketURL string `json:"websocketUrl"`
	}
	if e := cl.Do("POST", "/api/nodes/"+url.PathEscape(ref.ID)+"/"+endpoint, body, &created); e != nil {
		return nil, e
	}

	ws, err := dialSession(cl.Base, created.WebsocketURL)
	if err != nil {
		return nil, proto.Err(0, "NETWORK", err.Error())
	}
	defer ws.CloseNow()
	start := time.Now()

	if direction == "upload" {
		go func() { // send the local file as 64KB binary chunks with progress
			total := len(uploadData)
			for off := 0; off < total; off += 64 * 1024 {
				end := off + 64*1024
				if end > total {
					end = total
				}
				wctx, cancel := context.WithTimeout(ctx, 10*time.Second)
				if err := ws.Write(wctx, websocket.MessageBinary, uploadData[off:end]); err != nil {
					cancel()
					return
				}
				cancel()
				if onUploadProgress != nil {
					onUploadProgress(end, total)
				}
			}
		}()
	}

	// Main loop: accumulate binary frames (download) until a terminal
	// FILE_RESULT / FILE_ERROR text frame (labeled break, no goto).
	var downloaded []byte
	var result *proto.FileResult
	var fileErr *proto.FileError
loop:
	for {
		kind, data, err := readWS(ctx, ws)
		if err != nil {
			break loop
		}
		switch kind {
		case "binary":
			if direction == "download" {
				downloaded = append(downloaded, data...)
				if onDownloadProgress != nil {
					onDownloadProgress(len(downloaded))
				}
			}
		case "text":
			var m proto.Message
			if json.Unmarshal(data, &m) != nil {
				continue
			}
			switch m.Type {
			case "FILE_BEGIN":
				// data stream start marker (no action)
			case "FILE_RESULT":
				var fr proto.FileResult
				if m.Decode(&fr) == nil {
					result = &fr
					break loop
				}
			case "FILE_ERROR":
				var fe proto.FileError
				if m.Decode(&fe) == nil {
					fileErr = &fe
					break loop
				}
			}
		}
	}
	if fileErr != nil {
		return nil, fileErrToAPI(fileErr)
	}
	if result == nil {
		return nil, proto.Err(0, "NETWORK", "session ended without result")
	}
	if !result.Ok { // the writing side already failed its own verify
		return nil, proto.Err(246, proto.CodeHashMismatch, "sha256 mismatch")
	}
	if direction == "download" {
		if err := os.MkdirAll(filepath.Dir(local), 0o755); err != nil {
			return nil, proto.Err(250, proto.CodeInternal, err.Error())
		}
		if err := os.WriteFile(local, downloaded, 0o600); err != nil {
			return nil, proto.Err(250, proto.CodeInternal, err.Error())
		}
		// client-side verify: recompute the hash of what actually arrived
		chk := sha256.Sum256(downloaded)
		if hex.EncodeToString(chk[:]) != result.Sha256 {
			_ = os.Remove(local)
			return nil, proto.Err(246, proto.CodeHashMismatch, "sha256 mismatch")
		}
	}
	return &fileTransferResult{
		Node:       label,
		Bytes:      result.Bytes,
		Sha256:     result.Sha256,
		Ok:         result.Ok,
		DurationMs: time.Since(start).Milliseconds(),
	}, nil
}

// runFileTransfer drives `xnc upload` / `xnc download`: resolve node → POST
// the session request (upload pre-reads the local file for size+sha256 and
// caps at 256MB) → dial the session WS → upload streams the local file as
// 64KB binary chunks / download accumulates binary frames → the terminal
// FILE_RESULT or FILE_ERROR frame ends the loop → download writes the file
// and re-verifies the sha256 locally (the agent's hash is never trusted
// blindly: ok=false or a hash mismatch exits 246, FILE_NOT_FOUND 244).
func runFileTransfer(cmd *cobra.Command, node, direction, local, remote string) error {
	cl, usage := dial(cmd, true)
	if usage != "" {
		return failUsage(cmd, usage)
	}
	ref, e := resolveNode(cl, node)
	if e != nil {
		return failAPI(cmd, e)
	}

	var onUp func(sent, total int)
	var onDown func(received int)
	if !jsonOut(cmd) {
		onUp = func(sent, total int) {
			pct := 100
			if total > 0 {
				pct = sent * 100 / total
			}
			fmt.Fprintf(os.Stderr, "\ruploading: %d/%d KB (%d%%)", sent/1024, total/1024, pct)
		}
		onDown = func(received int) {
			fmt.Fprintf(os.Stderr, "\rdownloading: %d KB", received/1024)
		}
	}
	res, apiErr := transferFile(cmd.Context(), cl, ref, direction, local, remote, onUp, onDown)
	if !jsonOut(cmd) {
		fmt.Fprintf(os.Stderr, "\r%42s\r", "") // clear progress line
	}
	if apiErr != nil {
		return failAPI(cmd, apiErr)
	}
	if jsonOut(cmd) {
		PrintJSON(true, map[string]any{
			"node": res.Node, "bytes": res.Bytes, "sha256": res.Sha256,
			"ok": res.Ok, "durationMs": res.DurationMs,
		}, nil)
		return nil
	}
	fmt.Printf("%s %s: %d bytes, sha256 %s (ok=%v)\n", direction, res.Node, res.Bytes, res.Sha256, res.Ok)
	return nil
}

// fileErrToAPI maps an agent FILE_ERROR frame to the stable APIError/exit codes:
// FILE_NOT_FOUND→244, FILE_TOO_LARGE/HASH_MISMATCH→246, else 250
// (ACCESS_DENIED/INTERNAL included). The agent's readable message field
// (e.g. the OS error text for a failed rename over a locked exe) is passed
// through when present, falling back to the code itself.
func fileErrToAPI(fe *proto.FileError) *proto.APIError {
	msg := fe.Message
	switch fe.Code {
	case proto.CodeFileNotFound:
		if msg == "" {
			msg = "file not found"
		}
		return proto.Err(244, fe.Code, msg)
	case proto.CodeFileTooLarge, proto.CodeHashMismatch:
		if msg == "" {
			msg = fe.Code
		}
		return proto.Err(246, fe.Code, msg)
	default:
		if msg == "" {
			msg = fe.Code
		}
		return proto.Err(250, fe.Code, msg)
	}
}
