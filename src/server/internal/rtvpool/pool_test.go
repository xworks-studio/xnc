package rtvpool

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"log/slog"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/stretchr/testify/require"

	"xnc/proto"
	"xnc/server/internal/config"
	"xnc/server/internal/db"
)

func dialRelay(t *testing.T, url string) *websocket.Conn {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c, _, err := websocket.Dial(ctx, url, nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = c.CloseNow() })
	return c
}

func sendMsg(t *testing.T, c *websocket.Conn, typ string, payload any) {
	t.Helper()
	msg, err := proto.NewMsg(typ, payload)
	require.NoError(t, err)
	b, err := json.Marshal(msg)
	require.NoError(t, err)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	require.NoError(t, c.Write(ctx, websocket.MessageText, b))
}

func readMsg(t *testing.T, c *websocket.Conn) proto.Message {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, data, err := c.Read(ctx)
	require.NoError(t, err)
	var m proto.Message
	require.NoError(t, json.Unmarshal(data, &m))
	return m
}

// TestServeRelayNoDBWriteBeforeChallenge：未认证连接（错误签名）不得写入 relays 表，
// 也不得覆盖已注册活跃 relay 的 endpoints/region。
func TestServeRelayNoDBWriteBeforeChallenge(t *testing.T) {
	st := db.OpenTestStore(t)
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	require.NoError(t, err)
	pubHex := hex.EncodeToString(pub)

	cfg := config.Config{RTVRelayAllowlist: []string{pubHex}}
	mgr := New(st, cfg, slog.Default(), "deadbeef", nil, nil)
	srv := httptest.NewServer(mgr.Handler())
	defer func() {
		mgr.Stop()
		srv.Close()
	}()
	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http")

	// 1. 陌生公钥发送错误签名：relays 表必须保持空。
	randPub, _, err := ed25519.GenerateKey(rand.Reader)
	require.NoError(t, err)
	cBad := dialRelay(t, wsURL)
	sendMsg(t, cBad, proto.TypeRelayRegister, proto.RelayRegister{
		PublicKey: hex.EncodeToString(randPub),
		Region:    "evil",
		Endpoints: []proto.EndpointDesc{{Transport: "wt", Host: "1.2.3.4", Port: 443}},
	})
	chMsg := readMsg(t, cBad)
	require.Equal(t, proto.TypeChallenge, chMsg.Type)
	var ch proto.Challenge
	require.NoError(t, chMsg.Decode(&ch))
	sendMsg(t, cBad, proto.TypeRelayChallengeResponse, proto.RelayChallengeResponse{
		RelayID: ch.RelayID, Signature: make([]byte, ed25519.SignatureSize),
	})
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	_, _, rerr := cBad.Read(ctx)
	cancel()
	require.Error(t, rerr)

	rows, err := st.Q().ListRelays(context.Background())
	require.NoError(t, err)
	require.Empty(t, rows, "unauthenticated register must not write to relays table")

	// 2. 合法 relay 认证上线。
	cGood := dialRelay(t, wsURL)
	sendMsg(t, cGood, proto.TypeRelayRegister, proto.RelayRegister{
		PublicKey: pubHex,
		Region:    "cn-east",
		Endpoints: []proto.EndpointDesc{
			{Transport: "wt", Host: "10.0.0.1", Port: 443},
			{Transport: "sdata", Host: "r1.example", Port: 443},
		},
		MaxSessions: 10,
	})
	chGoodMsg := readMsg(t, cGood)
	var chGood proto.Challenge
	require.NoError(t, chGoodMsg.Decode(&chGood))
	sendMsg(t, cGood, proto.TypeRelayChallengeResponse, proto.RelayChallengeResponse{
		RelayID:   chGood.RelayID,
		Signature: ed25519.Sign(priv, []byte(chGood.Nonce)),
	})
	cfgMsg := readMsg(t, cGood)
	require.Equal(t, proto.TypeRelayConfig, cfgMsg.Type)

	require.Eventually(t, func() bool {
		return len(mgr.Snapshot()) == 1
	}, 2*time.Second, 20*time.Millisecond)

	// 3. 攻击者冒用同一 pubkey 伪造 region/endpoints 但签名失败：原记录不得被覆盖。
	cSpoof := dialRelay(t, wsURL)
	sendMsg(t, cSpoof, proto.TypeRelayRegister, proto.RelayRegister{
		RelayID:   chGood.RelayID,
		PublicKey: pubHex,
		Region:    "poisoned",
		Endpoints: []proto.EndpointDesc{{Transport: "wt", Host: "6.6.6.6", Port: 443}},
	})
	chSpoofMsg := readMsg(t, cSpoof)
	var chSpoof proto.Challenge
	require.NoError(t, chSpoofMsg.Decode(&chSpoof))
	sendMsg(t, cSpoof, proto.TypeRelayChallengeResponse, proto.RelayChallengeResponse{
		RelayID:   chSpoof.RelayID,
		Signature: make([]byte, ed25519.SignatureSize),
	})
	ctx2, cancel2 := context.WithTimeout(context.Background(), 2*time.Second)
	_, _, rerr2 := cSpoof.Read(ctx2)
	cancel2()
	require.Error(t, rerr2)

	row, err := st.Q().GetRelay(context.Background(), chGood.RelayID)
	require.NoError(t, err)
	require.Equal(t, "cn-east", row.Region, "failed challenge must not overwrite active relay metadata")
}

// TestManagerConcurrentAssignAndRetire：并发 Assign/AssignData/Snapshot/RelayStatusChanged
// 无竞态，且 retired 同时清除 sticky 与 dataSticky。
func TestManagerConcurrentAssignAndRetire(t *testing.T) {
	mgr := New(nil, config.Config{}, slog.Default(), "deadbeef", nil, nil)
	defer mgr.Stop()

	c1 := &relayConn{
		id: "rl-1", status: "active", region: "cn", maxSess: 100, lastBeat: time.Now(),
		endpoints: []proto.EndpointDesc{
			{Transport: "wt", Host: "1.1.1.1", Port: 443},
			{Transport: "sdata", Host: "r1.xnc.app", Port: 443},
		},
		send: func(proto.Message) error { return nil },
	}
	mgr.attach(c1)

	a, ok := mgr.Assign("node-1")
	require.True(t, ok)
	require.Equal(t, "rl-1", a.RelayID)
	ad, ok := mgr.AssignData("node-1")
	require.True(t, ok)
	require.Equal(t, "rl-1", ad.RelayID)

	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 100; j++ {
				_, _ = mgr.Assign("node-1")
				_, _ = mgr.AssignData("node-1")
				_ = mgr.Snapshot()
			}
		}()
	}
	wg.Wait()

	mgr.RelayStatusChanged("rl-1", "retired")
	mgr.mu.Lock()
	_, hasMedia := mgr.sticky["node-1"]
	_, hasData := mgr.dataSticky["node-1"]
	mgr.mu.Unlock()
	require.False(t, hasMedia)
	require.False(t, hasData)
}

func TestLoadNormBandwidthAndSessions(t *testing.T) {
	mgr := New(nil, config.Config{}, slog.Default(), "deadbeef", nil, nil)
	defer mgr.Stop()

	now := time.Now()
	// Relay A 会话低但出口带宽 90% 饱和；Relay B 会话更高但带宽充裕。
	mgr.attach(&relayConn{
		id: "rl-a", status: "active", region: "cn", maxSess: 100, maxMbps: 500, lastBeat: now,
		stats: proto.RelayStats{Sessions: 10, MbpsOut: 450},
		send:  func(proto.Message) error { return nil },
	})
	mgr.attach(&relayConn{
		id: "rl-b", status: "active", region: "cn", maxSess: 100, maxMbps: 500, lastBeat: now,
		stats: proto.RelayStats{Sessions: 30, MbpsOut: 50},
		send:  func(proto.Message) error { return nil },
	})

	a, ok := mgr.Assign("node-bw")
	require.True(t, ok)
	require.Equal(t, "rl-b", a.RelayID, "must avoid bandwidth-saturated relay")

	// 破平：相同会话占比下应选择带宽负载更低的 relay。
	mgr2 := New(nil, config.Config{}, slog.Default(), "deadbeef", nil, nil)
	defer mgr2.Stop()
	mgr2.attach(&relayConn{
		id: "rl-c", status: "active", region: "cn", maxSess: 100, maxMbps: 500, lastBeat: now,
		stats: proto.RelayStats{Sessions: 20, MbpsOut: 200},
		send:  func(proto.Message) error { return nil },
	})
	mgr2.attach(&relayConn{
		id: "rl-d", status: "active", region: "cn", maxSess: 100, maxMbps: 500, lastBeat: now,
		stats: proto.RelayStats{Sessions: 20, MbpsOut: 50},
		send:  func(proto.Message) error { return nil },
	})
	a2, ok := mgr2.Assign("node-tie")
	require.True(t, ok)
	require.Equal(t, "rl-d", a2.RelayID)

	snaps := mgr2.Snapshot()
	require.Len(t, snaps, 2)
	_, hasScore := snaps[0]["loadScore"]
	require.True(t, hasScore, "snapshot must expose loadScore")
}

func TestAssignRegionAffinity(t *testing.T) {
	mgr := New(nil, config.Config{}, slog.Default(), "deadbeef", nil, nil)
	defer mgr.Stop()

	now := time.Now()
	hz := &relayConn{
		id: "rl-hz", status: "active", region: "cn-hangzhou", maxSess: 100, maxMbps: 500, lastBeat: now,
		stats: proto.RelayStats{Sessions: 30, MbpsOut: 100},
		send:  func(proto.Message) error { return nil },
	}
	sg := &relayConn{
		id: "rl-sg", status: "active", region: "ap-southeast", maxSess: 100, maxMbps: 500, lastBeat: now,
		stats: proto.RelayStats{Sessions: 20, MbpsOut: 50},
		send:  func(proto.Message) error { return nil },
	}
	mgr.attach(hz)
	mgr.attach(sg)

	// cn-hangzhou 负载 0.32 - 0.15 = 0.17 < ap-southeast 0.21，优先同区。
	a1, ok := mgr.AssignPreferred("node-r1", "cn-hangzhou")
	require.True(t, ok)
	require.Equal(t, "rl-hz", a1.RelayID)

	// 当同区达到 >=0.85 高压时停止加权，自动溢出至低负载异区。
	mgr.mu.Lock()
	hz.stats = proto.RelayStats{Sessions: 90, MbpsOut: 100}
	mgr.mu.Unlock()
	a2, ok := mgr.AssignPreferred("node-r2", "cn-hangzhou")
	require.True(t, ok)
	require.Equal(t, "rl-sg", a2.RelayID)
}

func TestAssignDataPreferredBandwidthAndSticky(t *testing.T) {
	mgr := New(nil, config.Config{}, slog.Default(), "deadbeef", nil, nil)
	defer mgr.Stop()

	now := time.Now()
	// 无 sdata 的低负载 relay 不得被数据面选中。
	mgr.attach(&relayConn{
		id: "rl-media-only", status: "active", region: "cn-hangzhou", maxSess: 100, maxMbps: 500, lastBeat: now,
		endpoints: []proto.EndpointDesc{{Transport: "wt", Host: "1.1.1.1", Port: 443}},
		stats:     proto.RelayStats{Sessions: 0, MbpsOut: 0},
		send:      func(proto.Message) error { return nil },
	})
	mgr.attach(&relayConn{
		id: "rl-sdata-busy", status: "active", region: "cn-hangzhou", maxSess: 100, maxMbps: 500, lastBeat: now,
		endpoints: []proto.EndpointDesc{{Transport: "sdata", Host: "r1.xnc.app", Port: 443}},
		stats:     proto.RelayStats{Sessions: 10, MbpsOut: 460},
		send:      func(proto.Message) error { return nil },
	})
	mgr.attach(&relayConn{
		id: "rl-sdata-ok", status: "active", region: "ap-southeast", maxSess: 100, maxMbps: 500, lastBeat: now,
		endpoints: []proto.EndpointDesc{{Transport: "sdata", Host: "r2.xnc.app", Port: 443}},
		stats:     proto.RelayStats{Sessions: 20, MbpsOut: 80},
		send:      func(proto.Message) error { return nil },
	})

	ad, ok := mgr.AssignDataPreferred("node-d1", "cn-hangzhou")
	require.True(t, ok)
	require.Equal(t, "rl-sdata-ok", ad.RelayID)

	// sticky 命中独立保留。
	mgr.mu.Lock()
	mgr.conns["rl-sdata-busy"].stats = proto.RelayStats{Sessions: 0, MbpsOut: 0}
	mgr.mu.Unlock()
	ad2, ok := mgr.AssignDataPreferred("node-d1", "cn-hangzhou")
	require.True(t, ok)
	require.Equal(t, "rl-sdata-ok", ad2.RelayID)
}
