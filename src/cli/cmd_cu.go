// cmd_cu.go — `xnc cu`：computer-use 会话客户端（2026-11-13 原生设计
// §9）。两种用法：
//
//	xnc cu <node> apps            无状态便捷命令：开短会话列顶层窗口
//	xnc cu <node> [--budget N]    有状态控制器：stdin JSONL 命令流驱动
//	                               snapshot/act，stdout 逐行 JSON envelope
//	                               （ref 仅会话内有效——控制器模式是连续
//	                               操作的唯一形态，spec §5.2/§9）
//
// JSONL 命令词汇：
//
//	{"cmd":"snapshot","scope":"all|apps","pid":0,"budget":0}
//	{"cmd":"act","ref":"e1","action":"click|type_text|press_key",
//	 "text":"...","key":"enter","method":"auto|global","clicks":1}
//	{"cmd":"quit"}
package main

import (
	"bufio"
	"context"
	"encoding/json"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/coder/websocket"
	"github.com/spf13/cobra"

	"xnc/proto"
)

func newCUCmd() *cobra.Command {
	var budget int
	var globalInput bool
	cmd := &cobra.Command{
		Use:   "cu <node> [apps]",
		Short: "Computer-use: enumerate and drive a node's GUI by element semantics (UIA)",
		Long: "Computer-use session client (element-semantic GUI automation).\n" +
			"  xnc cu <node> apps            one-shot: list top-level windows\n" +
			"  xnc cu <node>                 controller: JSONL commands on stdin, one JSON response per line",
		Args: cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			body := map[string]any{}
			if budget > 0 {
				body["budget"] = budget
			}
			if globalInput {
				body["globalInput"] = true
			}
			if len(args) > 1 && args[1] == "apps" {
				return runCUApps(cmd, args[0], body)
			}
			return runCUController(cmd, args[0], body)
		},
	}
	addJSONFlag(cmd)
	cmd.Flags().IntVar(&budget, "budget", 0,
		"element tree budget for the session (0 = engine default 1200)")
	cmd.Flags().BoolVar(&globalInput, "global-input", false,
		"request the real-input (SendInput) session half-gate; the node-side XNC_CU_GLOBAL_INPUT=1 machine knob must also be set")
	return cmd
}

// cuOpenSession 开 CU 会话并拨 WS（apps 与控制器共用;body 携带
// budget/globalInput 请求字段,2026-11-13 审查:此前恒空体,真实输入的
// 会话侧半门禁从 CLI 永远够不着）。')
func cuOpenSession(cmd *cobra.Command, nodeRef string, body map[string]any) (*websocket.Conn, *cuClient, error) {
	cl, usage := dial(cmd, true)
	if usage != "" {
		return nil, nil, failUsage(cmd, usage)
	}
	ref, e := resolveNode(cl, nodeRef)
	if e != nil {
		return nil, nil, failAPI(cmd, e)
	}
	var created struct {
		SessionID    string `json:"sessionId"`
		Token        string `json:"token"`
		WebsocketURL string `json:"websocketUrl"`
	}
	if e := cl.Do("POST", "/api/nodes/"+url.PathEscape(ref.ID)+"/computer-use", body, &created); e != nil {
		return nil, nil, failAPI(cmd, e)
	}
	ws, err := dialSession(cl.Base, created.WebsocketURL)
	if err != nil {
		return nil, nil, failAPI(cmd, proto.Err(0, "NETWORK", err.Error()))
	}
	return ws, &cuClient{ws: ws}, nil
}

// cuClient 会话 WS 上的 CU 帧收发（text = CuFrame JSON）。
type cuClient struct {
	ws *websocket.Conn
}

// send 发一条 CU 帧。
func (c *cuClient) send(ctx context.Context, f *proto.CuFrame) error {
	b, err := json.Marshal(f)
	if err != nil {
		return err
	}
	return c.ws.Write(ctx, websocket.MessageText, b)
}

// recv 读一条 CU 帧；会话级 CU_ERROR 映射为 *proto.APIError（稳定退出码
// 通道，spec §9 Agent-First 契约）。
func (c *cuClient) recv(ctx context.Context) (*proto.CuFrame, *proto.APIError) {
	for {
		typ, data, err := c.ws.Read(ctx)
		if err != nil {
			return nil, proto.Err(0, "NETWORK", err.Error())
		}
		if typ != websocket.MessageText {
			continue
		}
		var f proto.CuFrame
		if err := json.Unmarshal(data, &f); err != nil {
			return nil, proto.Err(0, "PROTOCOL", "malformed CU frame: "+err.Error())
		}
		if f.Type == proto.CuTypeError {
			var ce proto.CuError
			_ = json.Unmarshal(f.Payload, &ce)
			return nil, proto.Err(0, ce.Code, ce.Detail)
		}
		return &f, nil
	}
}

// runCUApps 无状态便捷命令：snapshot(apps) → 表格/JSON 打印 → 关会话。
func runCUApps(cmd *cobra.Command, nodeRef string, body map[string]any) error {
	ws, cu, err := cuOpenSession(cmd, nodeRef, body)
	if err != nil {
		return err
	}
	defer ws.CloseNow()

	ctx, cancel := context.WithTimeout(cmd.Context(), 30*time.Second)
	defer cancel()
	sf, ferr := proto.NewCuFrame(proto.CuTypeSnapshot, proto.CuSnapshot{Scope: "apps"})
	if ferr == nil {
		ferr = cu.send(ctx, sf)
	}
	if ferr != nil {
		return failAPI(cmd, proto.Err(0, "NETWORK", err.Error()))
	}
	f, apiErr := cu.recv(ctx)
	if apiErr != nil {
		return failAPI(cmd, apiErr)
	}
	if f.Type != proto.CuTypeTree {
		return failAPI(cmd, proto.Err(0, "PROTOCOL", "unexpected frame type "+f.Type))
	}
	var tree proto.CuTree
	if err := json.Unmarshal(f.Payload, &tree); err != nil {
		return failAPI(cmd, proto.Err(0, "PROTOCOL", "bad tree: "+err.Error()))
	}

	if jsonOut(cmd) {
		PrintJSON(true, tree, nil)
		return nil
	}
	rows := make([][]string, 0, len(tree.Apps))
	for _, a := range tree.Apps {
		rows = append(rows, []string{
			a.Name, a.Title, itoa(int(a.Pid)), rectString(a.Rect),
		})
	}
	printTable([]string{"PROCESS", "TITLE", "PID", "RECT"}, rows)
	return nil
}

// cuCommand JSONL 控制器命令形态（stdin 每行一条）。
type cuCommand struct {
	Cmd    string `json:"cmd"` // snapshot | act | quit
	Scope  string `json:"scope,omitempty"`
	Pid    uint32 `json:"pid,omitempty"`
	Budget int    `json:"budget,omitempty"`

	Ref    string `json:"ref,omitempty"`
	Action string `json:"action,omitempty"`
	Text   string `json:"text,omitempty"`
	Key    string `json:"key,omitempty"`
	Method string `json:"method,omitempty"`
	Clicks int    `json:"clicks,omitempty"`
}

// runCUController 有状态控制器:逐行读 stdin 命令 → 发 CU 帧 → 逐行打印
// envelope 响应。EOF/quit/致命错误退出。
func runCUController(cmd *cobra.Command, nodeRef string, body map[string]any) error {
	ws, cu, err := cuOpenSession(cmd, nodeRef, body)
	if err != nil {
		return err
	}
	defer ws.CloseNow()

	ctx := cmd.Context()
	br := bufio.NewReader(os.Stdin)
	for {
		line, err := br.ReadString('\n')
		if err != nil && line == "" {
			return nil // EOF:正常退出
		}
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		var c cuCommand
		if jerr := json.Unmarshal([]byte(line), &c); jerr != nil {
			PrintJSON(false, nil, proto.Err(0, proto.CodeInternal, "bad command line: "+jerr.Error()))
			continue
		}
		var f *proto.CuFrame
		switch c.Cmd {
		case "snapshot":
			nf, ferr := proto.NewCuFrame(proto.CuTypeSnapshot, proto.CuSnapshot{
				Scope: c.Scope, Pid: c.Pid, Budget: c.Budget})
			if ferr != nil {
				PrintJSON(false, nil, proto.Err(0, proto.CodeInternal, ferr.Error()))
				continue
			}
			f = nf
		case "act":
			nf, ferr := proto.NewCuFrame(proto.CuTypeAct, proto.CuAct{
				Ref: c.Ref, Action: c.Action, Text: c.Text, Key: c.Key,
				Method: c.Method, Clicks: c.Clicks})
			if ferr != nil {
				PrintJSON(false, nil, proto.Err(0, proto.CodeInternal, ferr.Error()))
				continue
			}
			f = nf
		case "quit":
			return nil
		case "":
			PrintJSON(false, nil, proto.Err(0, proto.CodeInternal, "missing cmd"))
			continue
		default:
			PrintJSON(false, nil, proto.Err(0, proto.CodeInternal, "unknown cmd "+c.Cmd))
			continue
		}
		if serr := cu.send(ctx, f); serr != nil {
			return failAPI(cmd, proto.Err(0, "NETWORK", serr.Error()))
		}
		resp, apiErr := cu.recv(ctx)
		if apiErr != nil {
			// CU_ERROR = 会话级终态(引擎死亡/不支持/离线),agent 随后即
			// 关 WS——继续循环只会在下一次 send 上以 NETWORK 二次报错,
			// 且退出码依赖输入顺序(审查 P1)。作为末行输出并按稳定码退出。')
			PrintJSON(false, nil, apiErr)
			return failAPI(cmd, apiErr)
		}
		var data any
		switch resp.Type {
		case proto.CuTypeTree:
			var tree proto.CuTree
			_ = json.Unmarshal(resp.Payload, &tree)
			data = tree
		case proto.CuTypeResult:
			var res proto.CuResult
			_ = json.Unmarshal(resp.Payload, &res)
			data = res
		default:
			data = json.RawMessage(resp.Payload)
		}
		PrintJSON(true, data, nil)
	}
}

func itoa(n int) string { return strconv.Itoa(n) }

func rectString(r [4]int) string {
	return strconv.Itoa(r[0]) + "," + strconv.Itoa(r[1]) + " " +
		strconv.Itoa(r[2]) + "," + strconv.Itoa(r[3])
}
