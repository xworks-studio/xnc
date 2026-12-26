// control.go — 控制连接生命周期（注册/挑战-应答/心跳/对账/配置/击杀）。
package main

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"fmt"
	"sync"
	"time"

	"github.com/coder/websocket"

	"xnc/proto"
	"xnc/rtv"
)

const (
	ctrlBackoffInit = 2 * time.Second
	ctrlBackoffMax  = 30 * time.Second
)

// controlLoop 指数退避重连：认证成功后重置退避，证书轮转触发零退避重连，
// 每次重连都从 srv.RelayID() 读取最新分配的 ID。
func controlLoop(ctx context.Context, serverURL, pubHex string, priv ed25519.PrivateKey,
	endpointsFn func() []proto.EndpointDesc, region string, maxSessions, maxMbpsOut int,
	srv *rtv.Server, verifier *rtv.Verifier, dataDir string, sessRouter *sessionRouter,
	certChanged func() <-chan struct{},
) {
	backoff := ctrlBackoffInit
	for {
		if ctx.Err() != nil {
			return
		}
		rotated, authed, err := controlSession(ctx, serverURL, srv.RelayID(), pubHex, priv, endpointsFn,
			region, maxSessions, maxMbpsOut, srv, verifier, dataDir, sessRouter, certChanged)
		if err != nil {
			log.Warn("control session ended", "err", err)
		}
		if authed || rotated {
			backoff = ctrlBackoffInit
		}
		if rotated {
			continue
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
		}
		backoff *= 2
		if backoff > ctrlBackoffMax {
			backoff = ctrlBackoffMax
		}
	}
}

func controlSession(ctx context.Context, serverURL, relayID, pubHex string, priv ed25519.PrivateKey,
	endpointsFn func() []proto.EndpointDesc, region string, maxSessions, maxMbpsOut int,
	srv *rtv.Server, verifier *rtv.Verifier, dataDir string, sessRouter *sessionRouter,
	certChanged func() <-chan struct{},
) (rotated bool, authed bool, err error) {
	dialCtx, dialCancel := context.WithTimeout(ctx, 15*time.Second)
	c, _, err := websocket.Dial(dialCtx, serverURL, nil)
	dialCancel()
	if err != nil {
		return false, false, fmt.Errorf("dial: %w", err)
	}
	defer c.CloseNow()
	c.SetReadLimit(64 * 1024)

	var sendMu sync.Mutex
	send := func(m proto.Message) error {
		b, err := json.Marshal(m)
		if err != nil {
			return err
		}
		sendMu.Lock()
		defer sendMu.Unlock()
		wctx, wcancel := context.WithTimeout(ctx, 10*time.Second)
		defer wcancel()
		return c.Write(wctx, websocket.MessageText, b)
	}

	reg, _ := proto.NewMsg(proto.TypeRelayRegister, proto.RelayRegister{
		RelayID: relayID, PublicKey: pubHex, Region: region,
		Endpoints: endpointsFn(), MaxSessions: maxSessions, MaxMbpsOut: maxMbpsOut,
		Version: "p1", ClockUnix: time.Now().Unix(),
	})
	if err := send(reg); err != nil {
		return false, false, err
	}

	rctx, rcancel := context.WithTimeout(ctx, 60*time.Second)
	_, data, err := c.Read(rctx)
	rcancel()
	if err != nil {
		return false, false, err
	}
	var msg proto.Message
	if json.Unmarshal(data, &msg) != nil || msg.Type != proto.TypeChallenge {
		return false, false, fmt.Errorf("expected challenge, got %s", msg.Type)
	}
	var ch proto.Challenge
	if msg.Decode(&ch) != nil {
		return false, false, fmt.Errorf("bad challenge")
	}
	if ch.RelayID != "" && ch.RelayID != relayID {
		if relayID != "" {
			return false, false, fmt.Errorf("server assigned different relay id")
		}
		relayID = ch.RelayID
		saveRelayID(dataDir, relayID)
		srv.SetRelayID(relayID)
		log.Info("relay id assigned", "relayId", relayID)
	}
	sig := ed25519.Sign(priv, []byte(ch.Nonce))
	cr, _ := proto.NewMsg(proto.TypeRelayChallengeResponse, proto.RelayChallengeResponse{
		RelayID: relayID, Signature: sig,
	})
	if err := send(cr); err != nil {
		return false, false, err
	}
	authed = true
	log.Info("control session authenticated", "relayId", relayID)

	// 认证通过即对账（上报在服会话集并携带 Gen=1）。
	live := srv.Hub.LiveSessions()
	rl := make([]proto.RelayLiveSession, 0, len(live))
	for _, e := range live {
		rl = append(rl, proto.RelayLiveSession{SessionID: e.SessionID, NodeID: e.NodeID, Gen: 1, Viewers: e.Viewers})
	}
	_ = send(proto.Message{Type: proto.TypeRelayReconcile,
		Payload: mustJSON(proto.RelayReconcile{Live: rl})})

	sessRouter.SetClosed(func(cl proto.RelaySessionClosed) {
		_ = send(proto.Message{Type: proto.TypeRelaySessionClosed, Payload: mustJSON(cl)})
	})
	defer sessRouter.SetClosed(nil)
	stats := newStatsReporter(srv, sessRouter, func(st proto.RelayStats) {
		_ = send(proto.Message{Type: proto.TypeRelayStats, Payload: mustJSON(st)})
	})
	defer stats.stop()

	hbStop := make(chan struct{})
	defer close(hbStop)
	go func() {
		t := time.NewTicker(30 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-hbStop:
				return
			case <-t.C:
				_ = send(proto.Message{Type: proto.TypeRelayHeartbeat,
					Payload: mustJSON(proto.RelayHeartbeat{ClockUnix: time.Now().Unix()})})
			}
		}
	}()

	var rotCh <-chan struct{}
	rotatedFlag := make(chan struct{}, 1)
	if certChanged != nil {
		rotCh = certChanged()
		go func() {
			select {
			case <-hbStop:
			case <-ctx.Done():
			case <-rotCh:
				log.Info("wt cert rotated; reconnecting control to re-register fingerprint")
				select {
				case rotatedFlag <- struct{}{}:
				default:
				}
				c.CloseNow()
			}
		}()
	}

	for {
		typ, data, err := c.Read(ctx)
		if err != nil {
			select {
			case <-rotatedFlag:
				return true, authed, err
			default:
				return false, authed, err
			}
		}
		if typ != websocket.MessageText {
			continue
		}
		var msg proto.Message
		if json.Unmarshal(data, &msg) != nil {
			continue
		}
		switch msg.Type {
		case proto.TypeRelayConfig:
			var cfg proto.RelayConfig
			if msg.Decode(&cfg) == nil && len(cfg.SigningPubkeys) > 0 {
				if err := verifier.SetKeys(cfg.SigningPubkeys); err != nil {
					log.Error("set signing keys failed", "err", err)
				} else {
					log.Info("signing pubkeys installed", "count", len(cfg.SigningPubkeys))
				}
			}
		case proto.TypeRelaySessionKill:
			var k proto.RelaySessionKill
			if msg.Decode(&k) == nil {
				srv.KillSession(k.NodeID, k.SessionID, k.Reason)
				sessRouter.Kill(k.NodeID, k.SessionID, k.Reason)
				log.Info("session killed", "node", k.NodeID, "sid", k.SessionID, "reason", k.Reason)
			}
		case proto.TypeRelayReconcile:
			var rec proto.RelayReconcile
			if msg.Decode(&rec) == nil && len(rec.Alive) > 0 {
				alive := make(map[string]bool, len(rec.Alive))
				for _, sid := range rec.Alive {
					alive[sid] = true
				}
				for _, ls := range srv.Hub.LiveSessions() {
					if !alive[ls.SessionID] {
						srv.KillSession(ls.NodeID, ls.SessionID, "reconcile-orphan")
					}
				}
				for _, sid := range sessRouter.ActiveSids() {
					if !alive[sid] {
						sessRouter.Kill("", sid, "reconcile-orphan")
					}
				}
			}
		case proto.TypeRelaySessionGrant:
			var g proto.RelaySessionGrant
			if msg.Decode(&g) == nil {
				srv.Hub.Arbiter().Grant(g.NodeID, g.SessionID, g.Holder)
			}
		case proto.TypeRelayHeartbeatAck:
		case proto.TypeError:
			log.Warn("server error frame", "payload", string(msg.Payload))
		}
	}
}
