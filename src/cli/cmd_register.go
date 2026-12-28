package main

// xnc register / deregister / status（spec §6.2 register 流程、§7 语义矩阵）。
// 本机注册态一律经 agent 控制管道 \\.\pipe\xnc-agentctl（§6.3）驱动——CLI
// 不读机器级文件；用户 JWT 只在 register 请求内内存传递（§5.1）。

import (
	"bufio"
	"context"
	"fmt"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"xnc/proto"
)

// ---- register ----

// clusterRef 是 GET /api/clusters 的条目（与 cluster list 同形）。
type clusterRef struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// registerPollInterval / registerPollTimeout：注册后轮询节点 online 的节奏
// （spec §6.2 第 4 步 ≤10s；测试注入缩短）。
var (
	registerPollInterval = 500 * time.Millisecond
	registerPollTimeout  = 10 * time.Second
)

func newRegisterCmd() *cobra.Command {
	var email string
	var yes, force bool
	cmd := &cobra.Command{
		Use:   "register",
		Short: "Register this machine as a node (login if needed, pick a cluster)",
		Long: `Bind this machine to an XNC cluster via the local agent service.

Logs in first if no session token is configured (interactive email+password,
or --email with the password on stdin), lists the clusters visible to the
account, then drives the agent service over its control pipe to enroll this
machine. Polls until the node is online and prints the panel URL.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			cfg, _ := LoadConfig()
			server, token := resolveServer(cmd, cfg), resolveToken(cmd, cfg)

			// 第 1 步：确保用户 JWT（§6.2）。
			if token == "" {
				s, t, err := registerLogin(cmd, cfg, server, email)
				if err != nil {
					return err
				}
				server, token = s, t
			} else {
				if cfg.RememberedEmail != "" {
					outf(cmd, "using session %s\n", cfg.RememberedEmail)
				}
			}
			cl := NewClient(server, token)

			// 第 2 步：管道预检——已注册且未 --force 时提示当前绑定（§6.2）。
			st, err := agentctlCall(agentctlReq{Op: agentctlOpStatus})
			if err != nil {
				return failAPI(cmd, errPipeUnreachable(err))
			}
			if !st.OK {
				return failPipeOp(cmd, st)
			}
			if (st.State == agentctlStateRegistered || st.State == agentctlStateOnline) && !force {
				return failAPI(cmd, proto.Err(409, proto.CodeNodeAlreadyEnrolled,
					fmt.Sprintf("machine already registered to cluster %s (node %s) at %s - re-run with --force to re-register",
						st.ClusterID, st.NodeID, st.Server)))
			}

			// 第 3 步：列出并选择 cluster。
			var clusters []clusterRef
			if e := cl.Do("GET", "/api/clusters", nil, &clusters); e != nil {
				return failAPI(cmd, e)
			}
			var cluster clusterRef
			switch len(clusters) {
			case 0:
				return failAPI(cmd, proto.Err(404, proto.CodeClusterNotFound,
					"no clusters visible to this account - ask an admin to add you to a cluster first"))
			case 1:
				cluster = clusters[0]
				outf(cmd, "cluster: %s (%s)\n", cluster.Name, cluster.ID)
				if !yes && !confirmRegister(cmd, cluster) {
					return failUsage(cmd, "aborted")
				}
			default:
				cluster, err = selectCluster(cmd, clusters)
				if err != nil {
					return err
				}
			}

			// 第 4 步：电源策略（远程管理前置——显示器必须保持可见,
			// 合盖不触发睡眠;失败仅告警不阻断注册）。
			outf(cmd, "configuring power settings for remote management...\n")
			applied, failed := applyPowerSettings()
			for _, a := range applied {
				outf(cmd, "  ✓ %s\n", a)
			}
			for _, f := range failed {
				outf(cmd, "  ⚠ %s (run from an elevated terminal to fix)\n", f)
			}

			// 第 5 步：--force 先反注册（忽略 not_registered），再注册。
			if force {
				resp, err := agentctlCall(agentctlReq{Op: agentctlOpDeregister})
				if err != nil {
					return failAPI(cmd, errPipeUnreachable(err))
				}
				if !resp.OK && !strings.HasPrefix(resp.Error, "not_registered") {
					return failPipeOp(cmd, resp)
				}
				if resp.OK {
					outf(cmd, "deregistered previous binding\n")
				}
			}
			resp, err := agentctlCall(agentctlReq{
				Op: agentctlOpRegister, Server: server, ClusterID: cluster.ID, JWT: token})
			if err != nil {
				return failAPI(cmd, errPipeUnreachable(err))
			}
			if !resp.OK {
				return failPipeOp(cmd, resp)
			}

			// 第 5 步：轮询节点 online 后打印节点与面板入口。
			node, apiErr, online := pollNodeOnline(cl, resp.NodeID)
			if apiErr != nil {
				return failAPI(cmd, apiErr)
			}
			if jsonOut(cmd) {
				PrintJSON(true, map[string]any{
					"nodeId": resp.NodeID, "name": node.Name,
					"cluster": cluster.Name, "clusterId": cluster.ID,
					"server": server, "online": online}, nil)
				return nil
			}
			outf(cmd, "registered %s (node %s) to cluster %s (%s)\n",
				node.Name, resp.NodeID, cluster.Name, cluster.ID)
			if !online {
				outf(cmd, "warning: node not online yet - the agent may still be connecting\n")
			}
			outf(cmd, "panel: %s\n", server)
			return nil
		},
	}
	cmd.Flags().StringVar(&email, "email", "", "account email for the inline login")
	cmd.Flags().BoolVar(&yes, "yes", false, "skip the single-cluster confirmation prompt")
	cmd.Flags().BoolVar(&force, "force", false, "deregister first, then register (rebind; requires admin)")
	addJSONFlag(cmd)
	return cmd
}

// registerLogin 是 register 内联的会话获取：镜像 login 命令的两种形态
// （TTY 交互流；非交互严格 flag + stdin 一行密码），成功后按现行约定存
// config。密码经共享 stdin 行读取器（后续 cluster 选择仍能读到下一行）。
func registerLogin(cmd *cobra.Command, cfg Config, server, email string) (string, string, error) {
	s, token, user, err := authenticateUser(cmd, cfg, server, email, stdinLine)
	if err != nil {
		return "", "", err
	}
	outf(cmd, "logged in as %s\n", user.Email)
	return s, token, nil
}

// confirmRegister 单 cluster 确认（空输入/EOF 默认继续；§6.2「仅一个时
// 确认即过」）。
func confirmRegister(cmd *cobra.Command, cluster clusterRef) bool {
	outf(cmd, "register this machine to cluster %s (%s)? [Y/n]: ", cluster.Name, cluster.ID)
	switch strings.ToLower(stdinLine()) {
	case "", "y", "yes":
		return true
	default:
		return false
	}
}

// selectCluster 多 cluster 编号选择：非法输入重试，EOF/空输入中止。
func selectCluster(cmd *cobra.Command, clusters []clusterRef) (clusterRef, error) {
	for i, c := range clusters {
		outf(cmd, "%d) %s (%s)\n", i+1, c.Name, c.ID)
	}
	for {
		outf(cmd, "select cluster [1-%d]: ", len(clusters))
		line := stdinLine()
		if line == "" {
			return clusterRef{}, failUsage(cmd, "cluster selection aborted")
		}
		n, err := strconv.Atoi(line)
		if err == nil && n >= 1 && n <= len(clusters) {
			return clusters[n-1], nil
		}
		outf(cmd, "xnc: invalid choice %q\n", line)
	}
}

// pollNodeOnline 轮询 GET /api/nodes/{id} 至 status online（§6.2 第 4 步）；
// API 错误视为瞬态重试至时限，超时后返回最后状态（注册已成功，不据此失败）。
func pollNodeOnline(cl *Client, nodeID string) (nodeDTO, *proto.APIError, bool) {
	deadline := time.Now().Add(registerPollTimeout)
	for {
		var n nodeDTO
		e := cl.Do("GET", "/api/nodes/"+url.PathEscape(nodeID), nil, &n)
		if e == nil && n.Status == "online" {
			return n, nil, true
		}
		if time.Now().After(deadline) {
			if e != nil {
				return nodeDTO{}, e, false
			}
			return n, nil, false
		}
		time.Sleep(registerPollInterval)
	}
}

// ---- deregister ----

func newDeregisterCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "deregister",
		Short: "Remove this machine's node registration (requires an admin console)",
		Long: `Unregister this machine via the local agent service.

The agent disconnects from the server, deletes the node server-side and drops
the machine binding (the node identity key is kept for re-registration). The
control pipe requires the caller to be an administrator; run this from an
elevated console.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			resp, err := agentctlCall(agentctlReq{Op: agentctlOpDeregister})
			if err != nil {
				return failAPI(cmd, errPipeUnreachable(err))
			}
			if !resp.OK {
				return failPipeOp(cmd, resp)
			}
			if jsonOut(cmd) {
				PrintJSON(true, map[string]any{"deregistered": true}, nil)
				return nil
			}
			fmt.Println("deregistered")
			return nil
		},
	}
	addJSONFlag(cmd)
	return cmd
}

// ---- status（本机块 + 会话块，§7） ----

func newStatusCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "status",
		Short: "Show local registration state and the current user session",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			// 本机块：管道 status（短时限；不可达是提示而非错误——已安装
			// 未注册/未安装的机器仍要能看到会话块，§6.1）。
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			local := map[string]any{"reachable": false}
			var pairs [][2]string
			resp, err := agentctlRoundTrip(ctx, agentctlReq{Op: agentctlOpStatus})
			switch {
			case err != nil:
				pairs = [][2]string{
					{"state", "agent service not reachable"},
					{"hint", "is XNC installed and the XNCAgent service running?"},
				}
			case !resp.OK:
				return failPipeOp(cmd, resp)
			default:
				local["reachable"] = true
				local["state"] = resp.State
				pairs = append(pairs, [2]string{"state", resp.State})
				for _, p := range [][2]string{
					{"nodeId", resp.NodeID}, {"clusterId", resp.ClusterID},
					{"server", resp.Server}, {"channel", resp.Channel},
					{"version", resp.Version},
				} {
					if p[1] != "" {
						local[p[0]] = p[1]
						pairs = append(pairs, p)
					}
				}
				if resp.Update != nil {
					u := map[string]any{"phase": resp.Update.Phase}
					line := resp.Update.Phase
					if resp.Update.From != "" || resp.Update.To != "" {
						u["from"], u["to"] = resp.Update.From, resp.Update.To
						line = resp.Update.Phase + " " + resp.Update.From + " -> " + resp.Update.To
					}
					local["update"] = u
					pairs = append(pairs, [2]string{"update", line})
				}
			}

			// 会话块：当前 config（flag/env 合并前的文件+env 视图）。
			cfg, _ := LoadConfig()
			session := map[string]any{
				"server": cfg.Server, "email": cfg.RememberedEmail,
				"token_present": cfg.Token != "",
			}
			if jsonOut(cmd) {
				PrintJSON(true, map[string]any{"local": local, "session": session}, nil)
				return nil
			}
			fmt.Println("local:")
			printKV(pairs)
			fmt.Println("session:")
			printKV([][2]string{
				{"server", emptyDash(cfg.Server)},
				{"email", emptyDash(cfg.RememberedEmail)},
				{"token", map[bool]string{true: "present", false: "none"}[cfg.Token != ""]},
			})
			return nil
		},
	}
	addJSONFlag(cmd)
	return cmd
}

// emptyDash renders empty strings as "-" for the session table.
func emptyDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

// ---- login 尾行提示（§10） ----

// printRegisterHint 经管道查注册态，unregistered 则提示 register；管道不可
// 达静默（login 不因 agent 缺席而失败/加行噪声以外的副作用）。
func printRegisterHint(cmd *cobra.Command) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	resp, err := agentctlRoundTrip(ctx, agentctlReq{Op: agentctlOpStatus})
	if err != nil || !resp.OK || resp.State != agentctlStateUnregistered {
		return
	}
	outf(cmd, "node not registered - run: xnc register\n")
}

// ---- stdin 行读取（同一次命令运行内共享缓冲，跨 prompt 不丢行） ----

var (
	stdinReader     *bufio.Reader
	stdinReaderFile *os.File
)

// stdinLine 读取一行 stdin（TrimSpace）；os.Stdin 变化（测试替换）时重建
// 共享 reader。EOF 返回空串。
func stdinLine() string {
	if stdinReader == nil || stdinReaderFile != os.Stdin {
		stdinReader, stdinReaderFile = bufio.NewReader(os.Stdin), os.Stdin
	}
	line, _ := stdinReader.ReadString('\n')
	return strings.TrimSpace(line)
}
