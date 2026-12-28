// cmd_update.go — `xnc update`：CLI 自更新（下载最新 release 的 CLI 制
// 品并自替换）。Windows 自替换标准舞：运行中 exe 不可覆写但可改名——
// 当前版本 → xnc.exe.old，新版本就位，下次运行清扫 .old。
package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"runtime"
	"time"

	"github.com/spf13/cobra"

	"xnc/proto"
)

type cliLatestInfo struct {
	Version string `json:"version"`
	SHA256  string `json:"sha256"`
	Size    int64  `json:"size"`
	Channel string `json:"channel"`
}

func newUpdateCmd() *cobra.Command {
	var channel string
	cmd := &cobra.Command{
		Use:   "update [--channel stable|dev]",
		Short: "Update the xnc CLI to the latest release",
		RunE: func(c *cobra.Command, _ []string) error {
			return runUpdate(c, channel)
		},
	}
	cmd.Flags().StringVar(&channel, "channel", "",
		"release channel (stable|dev; empty = saved preference or stable)")
	return cmd
}

func runUpdate(cmd *cobra.Command, channelFlag string) error {
	cl, usage := dial(cmd, true)
	if usage != "" {
		return failUsage(cmd, usage)
	}

	// 1. 元信息。
	// 频道解析：flag > 保存的偏好 > stable。非默认频道保存偏好。
	if channelFlag == "" {
		channelFlag = savedChannel()
	}
	if channelFlag == "" {
		channelFlag = "stable"
	}
	if channelFlag != "stable" && channelFlag != "dev" {
		return failUsage(cmd, "channel must be stable or dev")
	}
	saveChannel(channelFlag)

	var latest cliLatestInfo
	path := "/api/cli/latest?channel=" + channelFlag + "&os=" + runtime.GOOS
	if err := cl.Do("GET", path, nil, &latest); err != nil {
		return failAPI(cmd, err)
	}
	if latest.Version == cliVersion {
		fmt.Fprintf(cmd.OutOrStdout(), "Already up to date (%s, %s)\n", cliVersion, channelFlag)
		return nil
	}
	fmt.Fprintf(cmd.OutOrStdout(), "%s -> %s [%s]\n", cliVersion, latest.Version, channelFlag)

	// 2. 下载（Bearer 认证的裸 HTTP；os 参数选平台制品，带 ctx 与长超时）。
	body, apiErr := downloadAuthenticated(cmd.Context(), cl, "/api/cli/download?channel="+channelFlag+"&os="+runtime.GOOS)
	if apiErr != nil {
		return failAPI(cmd, apiErr)
	}
	sum := sha256.Sum256(body)
	if hex.EncodeToString(sum[:]) != latest.SHA256 {
		return failAPI(cmd, proto.Err(0, proto.CodeHashMismatch, "sha256 mismatch (download corrupted?)"))
	}

	// 3. 自替换（rename 舞）。
	exe, err := os.Executable()
	if err != nil {
		return failAPI(cmd, proto.Err(0, proto.CodeInternal, err.Error()))
	}
	old := exe + ".old"
	_ = os.Remove(old)
	if err := os.Rename(exe, old); err != nil {
		return failAPI(cmd, proto.Err(0, proto.CodeInternal, "backup current: "+err.Error()))
	}
	if err := os.WriteFile(exe, body, 0o755); err != nil {
		_ = os.Rename(old, exe)
		return failAPI(cmd, proto.Err(0, proto.CodeInternal, "write new: "+err.Error()))
	}
	fmt.Fprintf(cmd.OutOrStdout(), "Updated to %s (old version backed up as %s, cleaned on next run)\n",
		latest.Version, old)
	return nil
}

// downloadAuthenticated 裸 HTTP GET（Bearer 头 + CLI UA + 5m 超时），解包标准 {"error":{...}}。
func downloadAuthenticated(ctx context.Context, cl *Client, path string) ([]byte, *proto.APIError) {
	dctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	req, err := http.NewRequestWithContext(dctx, http.MethodGet, cl.Base+path, nil)
	if err != nil {
		return nil, proto.Err(0, "NETWORK", err.Error())
	}
	if cl.Token != "" {
		req.Header.Set("Authorization", "Bearer "+cl.Token)
	}
	req.Header.Set("User-Agent", "xnc-cli/"+cliVersion)
	dlClient := &http.Client{Timeout: 5 * time.Minute}
	resp, err := dlClient.Do(req)
	if err != nil {
		return nil, proto.Err(0, "NETWORK", err.Error())
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		var env struct {
			Error *proto.APIError `json:"error"`
		}
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		if json.Unmarshal(b, &env) == nil && env.Error != nil && env.Error.Code != "" {
			env.Error.Status = resp.StatusCode
			return nil, env.Error
		}
		return nil, proto.Err(resp.StatusCode, proto.CodeInternal, fmt.Sprintf("HTTP %d", resp.StatusCode))
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, (128<<20)+1))
	if err != nil {
		return nil, proto.Err(0, "NETWORK", err.Error())
	}
	if len(body) > 128<<20 {
		return nil, proto.Err(0, proto.CodeFileTooLarge, "downloaded CLI exceeds 128MB limit")
	}
	return body, nil
}

// cleanupOldCLI 启动时清扫自更新残留（幂等）。.old2 是历史版本自更新
// 机制的遗物命名（现行代码只造 .old）——一并清理（2026-09-15 规范 §3.3；
// 实测 XIAOXIN 安装目录残留 11MB 的 xnc.exe.old2 无人认领）。
func cleanupOldCLI() {
	if exe, err := os.Executable(); err == nil {
		_ = os.Remove(exe + ".old")
		_ = os.Remove(exe + ".old2")
	}
}

// savedChannel 仅从 config.json 读取频道偏好（不合并环境变量）。
func savedChannel() string {
	cfg, _ := readConfigFile()
	return cfg.Channel
}

// saveChannel 仅改写磁盘 config.json 的 channel 字段，绝不把 XNC_TOKEN/XNC_SERVER 环境变量落盘。
func saveChannel(ch string) {
	cfg, _ := readConfigFile()
	if cfg.Channel == ch {
		return
	}
	cfg.Channel = ch
	_ = SaveConfig(cfg)
}
