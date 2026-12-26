package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/coder/websocket"

	"xnc/proto"
)

// Client is a minimal XNC REST client.
type Client struct {
	Base  string
	Token string
	HTTP  *http.Client
}

func NewClient(server, token string) *Client {
	return &Client{Base: strings.TrimRight(server, "/"), Token: token,
		HTTP: &http.Client{Timeout: 30 * time.Second}}
}

// Do performs a request against the server. Server errors decode into
// *proto.APIError ({"error":{"code","message"}}); network failures are
// reported with code "NETWORK" so ExitCode maps them to 245.
func (c *Client) Do(method, path string, body, out any) *proto.APIError {
	var rdr io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rdr = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, c.Base+path, rdr)
	if err != nil {
		return proto.Err(0, "NETWORK", err.Error())
	}
	if c.Token != "" {
		req.Header.Set("Authorization", "Bearer "+c.Token)
	}
	req.Header.Set("Content-Type", "application/json")
	// UA 携带 CLI 版本（Stage B 起 server 据此判定会话数据面路由：旧 CLI
	// 无 UA = 绝对 wss URL 兼容性缺口，回落主站旧路径）。
	req.Header.Set("User-Agent", "xnc-cli/"+cliVersion)
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return proto.Err(0, "NETWORK", err.Error())
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		var e struct {
			Error *proto.APIError `json:"error"`
		}
		_ = json.NewDecoder(resp.Body).Decode(&e)
		if e.Error != nil {
			e.Error.Status = resp.StatusCode
			return e.Error
		}
		return proto.Err(resp.StatusCode, proto.CodeInternal, resp.Status)
	}
	if out != nil {
		return jsonAsAPIErr(json.NewDecoder(resp.Body).Decode(out))
	}
	return nil
}

func jsonAsAPIErr(err error) *proto.APIError {
	if err == nil {
		return nil
	}
	return proto.Err(0, proto.CodeInternal, err.Error())
}

// OpenSession 发起节点会话请求并拨通会话 WebSocket（统一 7 处重复模板）。
func (c *Client) OpenSession(nodeID, endpoint string, body any) (*websocket.Conn, *proto.APIError) {
	var created struct {
		SessionID    string `json:"sessionId"`
		Token        string `json:"token"`
		WebsocketURL string `json:"websocketUrl"`
	}
	if e := c.Do("POST", "/api/nodes/"+url.PathEscape(nodeID)+"/"+endpoint, body, &created); e != nil {
		return nil, e
	}
	ws, err := dialSession(c.Base, created.WebsocketURL)
	if err != nil {
		return nil, proto.Err(0, "NETWORK", err.Error())
	}
	return ws, nil
}
