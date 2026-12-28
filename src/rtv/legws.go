// legws.go — 浏览器腿（兜底）：WebSocket /ws（TCP，经 caddy 反代到
// xnc-server:8080 的主 mux）。文本帧 = 控制消息（JSON，与 WT 控制流同构、
// 无长度前缀）；二进制帧 = 媒体包下行（可靠有序——FEC 在此腿无丢包场景，
// 仅保持协议同构）。连接期经 AuthViewer 回调完成会话 token 鉴权。
package rtv

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/coder/websocket"
)

const wsMediaQueueCap = 64

var errWSQueueFull = errors.New("rtv: ws viewer media queue full")

// WSHandler 返回挂到主 HTTP mux 的 /ws 处理器（caddy → xnc-server:8080）。
func (s *Server) WSHandler() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		binding, apiErr := s.authViewer(r.URL.Query().Get("token"))
		if apiErr != nil {
			http.Error(w, apiErr.Message, apiErr.Status)
			return
		}
		c, err := websocket.Accept(w, r, &websocket.AcceptOptions{
			OriginPatterns: s.WSOrigins,
		})
		if err != nil {
			return
		}
		s.handleWSSession(binding, c)
	}
}

func (s *Server) handleWSSession(binding ViewerBinding, c *websocket.Conn) {
	v := newWSViewer(s.Hub.NextViewerID(), binding, c)
	slog.Info("rtv: ws viewer connected", "viewer", v.id, "node", binding.Node)

	cleanup := func() {
		s.Hub.RemoveViewer(v.Node(), v)
		v.Close()
	}
	defer cleanup()

	for {
		typ, data, err := c.Read(context.Background())
		if err != nil {
			slog.Info("rtv: ws viewer read ended", "viewer", v.id, "err", err)
			return
		}
		if typ != websocket.MessageText {
			continue // 忽略二进制上行
		}
		s.Host.Touch(v.Session())
		s.Hub.TouchViewer(v.Node(), v.Session()) // 持约续约（见 TouchViewer 注释）
		var m struct {
			Type string `json:"type"`
			Role string `json:"role"`
		}
		if err := json.Unmarshal(data, &m); err != nil {
			slog.Warn("rtv: bad ws json", "err", err)
			continue
		}
		switch m.Type {
		case "hello":
			// 未绑定到当前 host 会话才重试 AddViewer（host 掉线/被替换后
			// 此前会话的绑定已解除）。曾经的"只处理首条 hello"门闩导致
			// host 离线期间到达的 hello 被吞，host 回来后 viewer 永远卡死。
			if m.Role == "viewer" && !s.Hub.IsViewerBound(v.Node(), v) {
				s.Hub.AddViewer(v.Node(), v) // host 不在时下发 hostOffline，等下一条 hello 再试
			}
		default:
			if h := s.Hub.Host(v.Node()); h != nil {
				h.forwardToHost(data, v)
			} else {
				_ = v.SendControlJSON(mustJSON(map[string]any{"type": "hostOffline", "node": v.Node()}))
			}
		}
	}
}

// wsViewer WebSocket 适配器：媒体帧经有界队列异步写出，防止慢客户端
// 阻塞 host 扇出协程；写操作统一由 mu 串行化以符合 coder/websocket 约束。
type wsViewer struct {
	id        uint64
	binding   ViewerBinding
	conn      *websocket.Conn
	mu        sync.Mutex
	mediaCh   chan []byte
	done      chan struct{}
	closeOnce sync.Once
}

func newWSViewer(id uint64, binding ViewerBinding, conn *websocket.Conn) *wsViewer {
	v := &wsViewer{
		id:      id,
		binding: binding,
		conn:    conn,
		mediaCh: make(chan []byte, wsMediaQueueCap),
		done:    make(chan struct{}),
	}
	go v.writeLoop()
	return v
}

func (v *wsViewer) writeLoop() {
	for {
		select {
		case <-v.done:
			return
		case b := <-v.mediaCh:
			v.mu.Lock()
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			err := v.conn.Write(ctx, websocket.MessageBinary, b)
			cancel()
			v.mu.Unlock()
			if err != nil {
				v.Close()
				return
			}
		}
	}
}

func (v *wsViewer) ID() uint64          { return v.id }
func (v *wsViewer) Kind() string        { return "ws" }
func (v *wsViewer) CanControl() bool    { return v.binding.Control }
func (v *wsViewer) CanInput() bool      { return v.binding.Input }
func (v *wsViewer) DisplayName() string { return v.binding.Name }
func (v *wsViewer) Node() string        { return v.binding.Node }
func (v *wsViewer) Session() string     { return v.binding.Session }

func (v *wsViewer) SendDatagram(b []byte) error {
	select {
	case <-v.done:
		return errWSQueueFull
	case v.mediaCh <- b:
		return nil
	default:
		// 队列满直接丢弃，避免慢速 TCP 端阻塞整台主机扇出。
		return errWSQueueFull
	}
}

func (v *wsViewer) SendControlJSON(b json.RawMessage) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return v.conn.Write(ctx, websocket.MessageText, b)
}

func (v *wsViewer) Close() {
	v.closeOnce.Do(func() {
		close(v.done)
		_ = v.conn.Close(websocket.StatusNormalClosure, "bye")
	})
}
