// server.go — 管道服务循环:XNIP 帧 + M0 双向 HMAC 握手(proto/ipc,
// 镜像 xnc-shell server.go 时序)→ 可选 CU_CONFIG 配置帧 → CU 帧请求/
// 应答循环。net.Conn 承载(winio 生产 / net.Pipe 测试);UIA 后端要求
// STA——serveConn 内 LockOSThread 并在同一 OS 线程跑握手与全部引擎调用。
package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"

	"xnc/proto"
	"xnc/proto/ipc"
)

// cuConfig 0x0134 配置帧载荷:agent 握手后立即下发,携带会话侧
// (server Params)的预算与真实输入门禁位。uiahost 的全局输入双门禁
// = configFrame.globalInput ∧ 机器环境 XNC_CU_GLOBAL_INPUT(spec §11.3)。
type cuConfig struct {
	Budget      int  `json:"budget"`
	GlobalInput bool `json:"globalInput"`
}

// servePipe 监听 → 单连接 accept → 握手 → 引擎循环(单连接模型,镜像
// xnc-shell:握手失败即断连等下一个;连接断开即清理)。
func servePipe(pipeName string, secret []byte, b backend, backendErr error) error {
	ln, err := listenPipe(pipeName)
	if err != nil {
		return fmt.Errorf("uiahost: listen %s: %w", pipeName, err)
	}
	defer ln.Close()
	slog.Info("uiahost: pipe listening", "pipe", pipeName)

	for {
		conn, err := ln.Accept()
		if err != nil {
			return fmt.Errorf("uiahost: accept: %w", err)
		}
		if err := serveConn(conn, secret, b, backendErr); err != nil {
			slog.Warn("uiahost: connection ended", "err", err)
		}
		conn.Close()
	}
}

// serveConn 一条连接的完整生命周期。UIA/COM 调用全部在锁定的 OS 线程
// 上(APARTMENTTHREADED 契约:初始化线程 = 调用线程)。
func serveConn(conn net.Conn, secret []byte, b backend, backendErr error) error {
	// 线程锁由 run() 持有(COM STA 亲和;测试走 fake 后端无需锁)。

	if _, err := ipc.ServerHandshake(conn, secret, uint32(os.Getpid())); err != nil {
		return fmt.Errorf("handshake: %w", err)
	}
	slog.Info("uiahost: handshake ok")

	// 首帧:0x0134 CU_CONFIG(agent 握手后立即下发)。缺省(旧 agent
	// 直接发请求)则以默认预算 + 全局输入关起步——安全侧缺省。
	cfg := cuConfig{}
	pending, err := ipc.ReadFrame(conn)
	if err != nil {
		if errors.Is(err, io.EOF) || errors.Is(err, net.ErrClosed) {
			return nil
		}
		return fmt.Errorf("read first frame: %w", err)
	}
	if pending.MessageType == msgCuConfig {
		if err := json.Unmarshal(pending.Payload, &cfg); err != nil {
			return fmt.Errorf("bad config frame: %w", err)
		}
		pending = nil // 已消费;下一帧起为请求流
	}
	globalOK := cfg.GlobalInput && globalInputEnvEnabled()
	eng := newEngine(slog.Default(), b, backendErr, cfg.Budget, globalOK)
	defer eng.close() // 释放本连接全部注册的 COM 元素引用
	slog.Info("uiahost: session start", "budget", eng.budget, "globalInput", globalOK)

	for {
		if pending == nil {
			pending, err = ipc.ReadFrame(conn)
			if err != nil {
				if errors.Is(err, io.EOF) || errors.Is(err, net.ErrClosed) {
					return nil
				}
				return fmt.Errorf("read: %w", err)
			}
		}
		done, derr := dispatchFrame(conn, eng, pending)
		pending = nil
		if derr != nil {
			return derr
		}
		if done {
			return nil
		}
	}
}

// dispatchFrame 处理一帧;返回 (连接终结, 错误)。
func dispatchFrame(conn net.Conn, eng *engine, f *ipc.Frame) (bool, error) {
	switch f.MessageType {
	case ipc.MsgBye:
		return true, nil
	case msgCuRequest:
		resp := eng.handle(json.RawMessage(f.Payload))
		if resp == nil {
			// 引擎连错误帧都造不出(payload 异常);诚实断连。
			payload := mustJSONRaw(errFrameRaw(proto.CuCodeInternal, "engine nil response"))
			if err := writeResponse(conn, f.RequestID, payload); err != nil {
				return true, err
			}
			return true, errors.New("engine produced no response")
		}
		// 单次 Marshal 并校验帧上限:超限 CU_TREE(如海量窗口 × 重树)会把
		// ipc.WriteFrame 打进 panic(Frame.Encode 对 >9MiB 直接 panic)。
		payload, err := json.Marshal(resp)
		if err != nil {
			payload = mustJSONRaw(errFrameRaw(proto.CuCodeInternal, err.Error()))
		} else if len(payload) > cuFrameMaxBytes {
			payload = mustJSONRaw(errFrameRaw(proto.CuCodeBadRequest,
				"snapshot exceeds frame budget; lower budget / narrow pid scope"))
		}
		if err := writeResponse(conn, f.RequestID, payload); err != nil {
			return true, fmt.Errorf("write: %w", err)
		}
		return false, nil
	default:
		// 忽略不认识的消息类型(前向兼容)。
		slog.Warn("uiahost: unknown message type", "type", f.MessageType)
		return false, nil
	}
}

func writeResponse(conn net.Conn, reqID uint32, payload json.RawMessage) error {
	return ipc.WriteFrame(conn, &ipc.Frame{
		MessageType: msgCuResponse, RequestID: reqID, Payload: payload,
	})
}

func errFrameRaw(code, detail string) proto.CuFrame {
	return proto.CuFrame{Type: proto.CuTypeError,
		Payload: mustJSONRaw(proto.CuError{Code: code, Detail: detail})}
}

func mustJSONRaw(v any) json.RawMessage {
	b, _ := json.Marshal(v)
	return b
}
