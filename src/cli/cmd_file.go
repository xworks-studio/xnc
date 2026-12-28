package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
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

// transferFile 执行流式文件上传/下载会话（SHA-256 强校验），避免全量读入内存；
// 下载先落同目录临时文件，哈希通过后再原子重命名覆盖目标文件。
func transferFile(ctx context.Context, cl *Client, ref nodeRef, direction, local, remote string,
	onUploadProgress func(sent, total int64), onDownloadProgress func(received int64)) (*fileTransferResult, *proto.APIError) {
	label := ref.Label()
	body := map[string]any{"direction": direction, "path": remote}

	var uploadFile *os.File
	var uploadSize int64
	if direction == "upload" {
		f, err := os.Open(local)
		if err != nil {
			return nil, proto.Err(2, "USAGE", err.Error())
		}
		defer f.Close()
		fi, err := f.Stat()
		if err != nil {
			return nil, proto.Err(2, "USAGE", err.Error())
		}
		if fi.Size() > fileMaxBytes {
			return nil, proto.Err(2, "USAGE", "file exceeds 256MB")
		}
		hw := sha256.New()
		n, err := io.Copy(hw, io.LimitReader(f, fileMaxBytes+1))
		if err != nil {
			return nil, proto.Err(2, "USAGE", err.Error())
		}
		if n > fileMaxBytes {
			return nil, proto.Err(2, "USAGE", "file exceeds 256MB")
		}
		if _, err := f.Seek(0, io.SeekStart); err != nil {
			return nil, proto.Err(250, proto.CodeInternal, err.Error())
		}
		body["size"] = n
		body["sha256"] = hex.EncodeToString(hw.Sum(nil))
		uploadFile = f
		uploadSize = n
	}

	endpoint := "files/upload"
	if direction == "download" {
		endpoint = "files/download"
	}
	ws, apiErr := cl.OpenSession(ref.ID, endpoint, body)
	if apiErr != nil {
		return nil, apiErr
	}
	defer ws.CloseNow()
	start := time.Now()

	// 下载流式写入同目录临时文件 + 在线 SHA-256。
	var dlTmp *os.File
	var dlTmpPath string
	var dlHash = sha256.New()
	var dlBytes int64
	cleanupTmp := func() {
		if dlTmp != nil {
			_ = dlTmp.Close()
			dlTmp = nil
		}
		if dlTmpPath != "" {
			_ = os.Remove(dlTmpPath)
			dlTmpPath = ""
		}
	}
	defer cleanupTmp()

	// 上传发送协程（退出前必须等待收敛，避免进度回调与后续 stdout/stderr 输出竞争）。
	var upDone chan struct{}
	upCtx, cancelUp := context.WithCancel(ctx)
	defer cancelUp()
	if direction == "upload" {
		upDone = make(chan struct{})
		go func() {
			defer close(upDone)
			buf := make([]byte, 64*1024)
			var sent int64
			for {
				n, rerr := uploadFile.Read(buf)
				if n > 0 {
					wctx, cancel := context.WithTimeout(upCtx, 10*time.Second)
					we := ws.Write(wctx, websocket.MessageBinary, buf[:n])
					cancel()
					if we != nil {
						return
					}
					sent += int64(n)
					if onUploadProgress != nil {
						onUploadProgress(sent, uploadSize)
					}
				}
				if rerr != nil {
					return
				}
			}
		}()
	}

	var result *proto.FileResult
	var fileErr *proto.FileError
	var sizeErr *proto.APIError
loop:
	for {
		kind, data, err := readWS(ctx, ws)
		if err != nil {
			break loop
		}
		switch kind {
		case "binary":
			if direction == "download" {
				if dlBytes+int64(len(data)) > fileMaxBytes {
					sizeErr = proto.Err(246, proto.CodeFileTooLarge, "download exceeds 256MB limit")
					break loop
				}
				if dlTmp == nil {
					dir := filepath.Dir(local)
					if err := os.MkdirAll(dir, 0o755); err != nil {
						sizeErr = proto.Err(250, proto.CodeInternal, err.Error())
						break loop
					}
					tmp, err := os.CreateTemp(dir, ".xnc-dl-*.part")
					if err != nil {
						sizeErr = proto.Err(250, proto.CodeInternal, err.Error())
						break loop
					}
					dlTmp = tmp
					dlTmpPath = tmp.Name()
				}
				if _, err := dlTmp.Write(data); err != nil {
					sizeErr = proto.Err(250, proto.CodeInternal, err.Error())
					break loop
				}
				_, _ = dlHash.Write(data)
				dlBytes += int64(len(data))
				if onDownloadProgress != nil {
					onDownloadProgress(dlBytes)
				}
			}
		case "text":
			var m proto.Message
			if json.Unmarshal(data, &m) != nil {
				continue
			}
			switch m.Type {
			case "FILE_BEGIN":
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

	cancelUp()
	if upDone != nil {
		<-upDone
	}
	if sizeErr != nil {
		return nil, sizeErr
	}
	if fileErr != nil {
		return nil, fileErrToAPI(fileErr)
	}
	if result == nil {
		return nil, proto.Err(0, "NETWORK", "session ended without result")
	}
	if !result.Ok {
		return nil, proto.Err(246, proto.CodeHashMismatch, "sha256 mismatch")
	}
	if direction == "download" {
		gotSum := hex.EncodeToString(dlHash.Sum(nil))
		if gotSum != result.Sha256 {
			return nil, proto.Err(246, proto.CodeHashMismatch, "sha256 mismatch")
		}
		if dlTmp == nil {
			// 空文件（0 字节）路径：哈希已校验通过，原子创建空目标文件。
			dir := filepath.Dir(local)
			if err := os.MkdirAll(dir, 0o755); err != nil {
				return nil, proto.Err(250, proto.CodeInternal, err.Error())
			}
			tmp, err := os.CreateTemp(dir, ".xnc-dl-*.part")
			if err != nil {
				return nil, proto.Err(250, proto.CodeInternal, err.Error())
			}
			dlTmp = tmp
			dlTmpPath = tmp.Name()
		}
		if err := dlTmp.Chmod(0o600); err != nil {
			return nil, proto.Err(250, proto.CodeInternal, err.Error())
		}
		if err := dlTmp.Close(); err != nil {
			dlTmp = nil
			return nil, proto.Err(250, proto.CodeInternal, err.Error())
		}
		dlTmp = nil
		if err := os.Rename(dlTmpPath, local); err != nil {
			return nil, proto.Err(250, proto.CodeInternal, err.Error())
		}
		dlTmpPath = ""
	}
	return &fileTransferResult{
		Node:       label,
		Bytes:      result.Bytes,
		Sha256:     result.Sha256,
		Ok:         result.Ok,
		DurationMs: time.Since(start).Milliseconds(),
	}, nil
}

func runFileTransfer(cmd *cobra.Command, node, direction, local, remote string) error {
	cl, usage := dial(cmd, true)
	if usage != "" {
		return failUsage(cmd, usage)
	}
	ref, e := resolveNode(cl, node)
	if e != nil {
		return failAPI(cmd, e)
	}

	var onUp func(sent, total int64)
	var onDown func(received int64)
	if !jsonOut(cmd) {
		onUp = func(sent, total int64) {
			pct := int64(100)
			if total > 0 {
				pct = sent * 100 / total
			}
			fmt.Fprintf(os.Stderr, "\ruploading: %d/%d KB (%d%%)", sent/1024, total/1024, pct)
		}
		onDown = func(received int64) {
			fmt.Fprintf(os.Stderr, "\rdownloading: %d KB", received/1024)
		}
	}
	res, apiErr := transferFile(cmd.Context(), cl, ref, direction, local, remote, onUp, onDown)
	if !jsonOut(cmd) {
		fmt.Fprintf(os.Stderr, "\r%42s\r", "")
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
