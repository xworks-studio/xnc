//go:build windows

// cu_windows.go — CU 处理器的 Windows 实现:core START_TOOL → 直拨
// xnc-uia 管道 → 双向泵。
package session

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"time"

	"github.com/Microsoft/go-winio"
	"github.com/coder/websocket"

	"xnc/agent/coreclient"
	"xnc/proto"
	"xnc/proto/ipc"
)

// xnc-uia 管道消息集(uiahost/message.go 镜像;与 shellpipe↔shellhost
// 的镜像惯例一致)。
const (
	msgCuRequest  uint16 = 0x0132
	msgCuResponse uint16 = 0x0133
	msgCuConfig   uint16 = 0x0134
)

const (
	cuCoreTimeout     = 15 * time.Second // START_TOOL 含 spawn + 管道就绪等待
	cuPipeDialTimeout = 5 * time.Second
	cuPipeReadFactor  = 2 // 管道帧读上限 = 会话帧上限(同 8MiB,见下)
)

// Handle 会话主流程(engine.Handler 契约):WS 与引擎管道互泵;任一侧
// 断开 → StopTool + 返回。
func (h *CU) Handle(ctx context.Context, ws *websocket.Conn, sessionID string, params json.RawMessage) {
	log := h.Log
	if log == nil {
		log = slog.Default()
	}
	p, ok := h.parseParams(params)
	if !ok {
		log.Warn("cu: bad params", "session", sessionID)
		h.writeError(ws, proto.CuCodeBadRequest, "malformed computer-use params")
		return
	}

	// 凭据解析失败 = 无 XNCCore → CU_ENGINE_OFFLINE(与 desktop 不注册
	// 不同:desktop 缺 core 不注册 kind;CU 已注册,须回信)。
	corePipe, coreSecret, err := coreclient.ResolveCoreEndpoint(h.StateDir)
	if err != nil {
		log.Error("cu: core endpoint unavailable", "err", err)
		h.writeError(ws, proto.CuCodeEngineOffline, "xnc-core unavailable: "+err.Error())
		return
	}
	dctx, dcancel := context.WithTimeout(context.Background(), cuCoreTimeout)
	defer dcancel()
	_ = dctx // START_TOOL 自带 rpcTimeout;此处 ctx 保留给后续按需收紧
	core, err := coreclient.Dial(corePipe, coreSecret)
	if err != nil {
		h.writeError(ws, proto.CuCodeEngineOffline, "dial xnc-core: "+err.Error())
		return
	}
	defer core.Close()

	pid, pipeName, uiaSecret, err := core.StartTool(coreclient.WTSActiveConsole, coreclient.TokenUser)
	if err != nil {
		log.Error("cu: start_tool failed", "err", err)
		h.writeError(ws, proto.CuCodeEngineOffline, "start xnc-uia: "+err.Error())
		return
	}
	log.Info("cu: engine spawned", "session", sessionID, "pid", pid)
	defer func() {
		if err := core.StopTool(pid); err != nil {
			log.Warn("cu: stop_tool failed", "pid", pid, "err", err)
		}
	}()

	// 直拨 xnc-uia 管道(XNIP + M0 HMAC 客户端半边,coreclient.Dial 同
	// 款时序;目标换成本地 xnc-uia)。
	pconn, err := dialUIAPipe(pipeName, uiaSecret)
	if err != nil {
		h.writeError(ws, proto.CuCodeEngineOffline, "dial xnc-uia: "+err.Error())
		return
	}
	defer pconn.Close()

	// CU_CONFIG 首帧:会话侧预算与真实输入门禁位。
	cfg, _ := json.Marshal(struct {
		Budget      int  `json:"budget"`
		GlobalInput bool `json:"globalInput"`
	}{Budget: p.Budget, GlobalInput: p.GlobalInput})
	if err := ipc.WriteFrame(pconn, &ipc.Frame{MessageType: msgCuConfig, Payload: cfg}); err != nil {
		h.writeError(ws, proto.CuCodeEngineOffline, "send config: "+err.Error())
		return
	}

	h.pump(ctx, ws, pconn, sessionID)
}

// pump 双向透传:WS text(CuFrame JSON)↔ 管道 0x0132/0x0133。引擎死
// (管道断)→ CU_ERROR CU_ENGINE_OFFLINE 后返回;客户端断 → 返回。
func (h *CU) pump(ctx context.Context, ws *websocket.Conn, pconn net.Conn, sessionID string) {
	log := h.Log
	if log == nil {
		log = slog.Default()
	}
	errCh := make(chan error, 2)

	// WS → 管道:text 帧原样转发;binary 帧忽略(CU 全 JSON)。
	go func() {
		for {
			typ, data, err := ws.Read(ctx)
			if err != nil {
				errCh <- err // WS 侧断开:无需通知(对端自己知道)
				return
			}
			if typ != websocket.MessageText {
				continue
			}
			if err := ipc.WriteFrame(pconn, &ipc.Frame{MessageType: msgCuRequest, Payload: data}); err != nil {
				errCh <- fmt.Errorf("%w: write: %v", errPipeSide, err)
				return
			}
		}
	}()

	// 管道 → WS。
	go func() {
		for {
			f, err := ipc.ReadFrame(pconn)
			if err != nil {
				errCh <- fmt.Errorf("%w: read: %v", errPipeSide, err)
				return
			}
			switch f.MessageType {
			case msgCuResponse:
				if err := ws.Write(ctx, websocket.MessageText, f.Payload); err != nil {
					errCh <- err
					return
				}
			case ipc.MsgBye:
				errCh <- nil
				return
			default:
				// 前向兼容:未知帧忽略。
			}
		}
	}()

	err := <-errCh
	log.Info("cu: session ended", "session", sessionID, "err", err)
	// 引擎死亡(管道侧错误)→ 通知客户端再收线;WS 侧断开不通知。
	if err != nil && errors.Is(err, errPipeSide) && ctx.Err() == nil {
		h.writeError(ws, proto.CuCodeEngineOffline, "engine pipe closed")
	}
}

// errPipeSide 泵内管道侧错误标记(区分 WS 侧断开)。
var errPipeSide = errors.New("cu: engine pipe side")

// dialUIAPipe 拨 xnc-uia 命名管道 + M0 客户端握手(coreclient.Dial 的
// 目标无关半边)。
func dialUIAPipe(pipeName string, secret []byte) (net.Conn, error) {
	ctx, cancel := context.WithTimeout(context.Background(), cuPipeDialTimeout)
	defer cancel()
	conn, err := winio.DialPipeContext(ctx, pipeName)
	if err != nil {
		return nil, fmt.Errorf("dial %s: %w", pipeName, err)
	}
	_ = conn.SetDeadline(time.Now().Add(cuPipeDialTimeout))
	myNonce := ipc.NewNonce()
	if err := ipc.WriteFrame(conn, &ipc.Frame{
		MessageType: ipc.MsgHello,
		Payload:     ipc.EncodeHello(uint32(os.Getpid()), myNonce),
	}); err != nil {
		conn.Close()
		return nil, fmt.Errorf("send hello: %w", err)
	}
	f, err := ipc.ReadFrame(conn)
	if err != nil {
		conn.Close()
		return nil, fmt.Errorf("read hello_proof: %w", err)
	}
	if f.MessageType != ipc.MsgHelloProof {
		conn.Close()
		return nil, fmt.Errorf("handshake: got %#x, want HELLO_PROOF", f.MessageType)
	}
	_, serverNonce, proof, err := ipc.DecodeHelloProof(f.Payload)
	if err != nil {
		conn.Close()
		return nil, fmt.Errorf("decode hello_proof: %w", err)
	}
	if !ipc.VerifyProof(secret, myNonce, proof) {
		conn.Close()
		return nil, errors.New("uia proof rejected")
	}
	if err := ipc.WriteFrame(conn, &ipc.Frame{
		MessageType: ipc.MsgProof,
		Payload:     ipc.EncodeProof(ipc.Proof(secret, serverNonce)),
	}); err != nil {
		conn.Close()
		return nil, fmt.Errorf("send proof: %w", err)
	}
	_ = conn.SetDeadline(time.Time{})
	return conn, nil
}
