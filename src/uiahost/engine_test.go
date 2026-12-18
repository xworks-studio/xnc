package main

import (
	"encoding/json"
	"errors"
	"net"
	"testing"

	"xnc/proto"
	"xnc/proto/ipc"
)

// fakeBackend 引擎单测替身:句柄 = 字符串;verify/act 行为可编程。
type fakeBackend struct {
	appsResult []proto.CuApp
	appsErr    error
	// verifyRid/verifyRect 对所有句柄生效;verifyErr 非空 = 元素失效。
	verifyRid  string
	verifyRect [4]int
	verifyErr  error
	// actErr / actResult 覆盖;actCalls 记录调用。
	actCalls []proto.CuAct
	actRes   proto.CuResult
	disposed []any
}

func (f *fakeBackend) apps(pid uint32) ([]proto.CuApp, error) {
	return f.appsResult, f.appsErr
}

func (f *fakeBackend) walk(app proto.CuApp, remaining *int, reg refRegister) (*proto.CuElement, bool, error) {
	root := &proto.CuElement{Role: "Window", Name: app.Title}
	root.Ref = reg("h:"+app.Title, "1/2", app.Rect, app.Hwnd)
	*remaining-- // 根节点同样计入共享额度(与生产 walk 一致)
	// 造 2 个子节点;额度耗尽时截断不注册。
	for i := 0; i < 2; i++ {
		c := &proto.CuElement{Role: "Button", Name: app.Title + "-btn"}
		if *remaining <= 0 {
			return root, true, nil
		}
		c.Ref = reg("h:btn", "1/2/3", [4]int{0, 0, 10, 10}, 0)
		*remaining--
		root.Children = append(root.Children, c)
	}
	return root, false, nil
}

func (f *fakeBackend) verify(h any) (string, [4]int, uint64, error) {
	if f.verifyErr != nil {
		return "", [4]int{}, 0, f.verifyErr
	}
	return f.verifyRid, f.verifyRect, 0, nil
}

func (f *fakeBackend) act(h any, cached cuRefEntry, a proto.CuAct, globalAllowed bool) proto.CuResult {
	f.actCalls = append(f.actCalls, a)
	if !f.actRes.Ok && f.actRes.Code != "" {
		return f.actRes
	}
	return proto.CuResult{Ok: true}
}

func (f *fakeBackend) dispose(h any) { f.disposed = append(f.disposed, h) }

func mustFrame(t *testing.T, typ string, payload any) json.RawMessage {
	t.Helper()
	f, err := proto.NewCuFrame(typ, payload)
	if err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(f)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func frameType(t *testing.T, raw json.RawMessage) (string, json.RawMessage) {
	t.Helper()
	var f proto.CuFrame
	if err := json.Unmarshal(raw, &f); err != nil {
		t.Fatal(err)
	}
	return f.Type, f.Payload
}

func TestEngineSnapshotRegistersRefs(t *testing.T) {
	fb := &fakeBackend{appsResult: []proto.CuApp{{Pid: 1, Title: "app", Rect: [4]int{0, 0, 9, 9}}}}
	e := newEngine(nil, fb, nil, 0, false)

	resp := e.handle(mustFrame(t, proto.CuTypeSnapshot, proto.CuSnapshot{}))
	typ, payload := frameType(t, marshalResp(t, resp))
	if typ != proto.CuTypeTree {
		t.Fatalf("type = %s", typ)
	}
	var tree proto.CuTree
	if err := json.Unmarshal(payload, &tree); err != nil {
		t.Fatal(err)
	}
	if tree.Seq != 1 || len(tree.Apps) != 1 || tree.Apps[0].Root == nil {
		t.Fatalf("tree = %+v", tree)
	}
	if tree.Apps[0].Root.Ref == "" || len(tree.Apps[0].Root.Children) != 2 {
		t.Fatalf("root = %+v", tree.Apps[0].Root)
	}

	// act 走通:verify 返回与注册一致的 rid/rect。
	fb.verifyRid, fb.verifyRect = "1/2", [4]int{0, 0, 9, 9}
	resp = e.handle(mustFrame(t, proto.CuTypeAct, proto.CuAct{Ref: "e1", Action: "click"}))
	typ, payload = frameType(t, marshalResp(t, resp))
	if typ != proto.CuTypeResult {
		t.Fatalf("type = %s", typ)
	}
	var res proto.CuResult
	if err := json.Unmarshal(payload, &res); err != nil {
		t.Fatal(err)
	}
	if !res.Ok {
		t.Fatalf("res = %+v", res)
	}
}

func TestEngineStaleRef(t *testing.T) {
	fb := &fakeBackend{appsResult: []proto.CuApp{{Pid: 1, Title: "app"}}}
	e := newEngine(nil, fb, nil, 0, false)
	e.handle(mustFrame(t, proto.CuTypeSnapshot, proto.CuSnapshot{}))

	// 几何漂移 > 8px → CU_STALE_REF。
	fb.verifyRid, fb.verifyRect = "1/2", [4]int{0, 0, 9, 100}
	resp := e.handle(mustFrame(t, proto.CuTypeAct, proto.CuAct{Ref: "e1", Action: "click"}))
	_, payload := frameType(t, marshalResp(t, resp))
	var res proto.CuResult
	if err := json.Unmarshal(payload, &res); err != nil {
		t.Fatal(err)
	}
	if res.Ok || res.Code != proto.CuCodeStaleRef {
		t.Fatalf("want stale-ref, got %+v", res)
	}

	// rid 变化(元素被替换)→ CU_STALE_REF。
	fb.verifyRid, fb.verifyRect = "9/9", [4]int{0, 0, 9, 9}
	resp = e.handle(mustFrame(t, proto.CuTypeAct, proto.CuAct{Ref: "e1", Action: "click"}))
	_, payload = frameType(t, marshalResp(t, resp))
	if err := json.Unmarshal(payload, &res); err != nil {
		t.Fatal(err)
	}
	if res.Ok || res.Code != proto.CuCodeStaleRef {
		t.Fatalf("want stale-ref, got %+v", res)
	}

	// verify 报错(元素消失)→ CU_STALE_REF。
	fb.verifyErr = errors.New("gone")
	resp = e.handle(mustFrame(t, proto.CuTypeAct, proto.CuAct{Ref: "e1", Action: "click"}))
	_, payload = frameType(t, marshalResp(t, resp))
	if err := json.Unmarshal(payload, &res); err != nil {
		t.Fatal(err)
	}
	if res.Ok || res.Code != proto.CuCodeStaleRef {
		t.Fatalf("want stale-ref, got %+v", res)
	}
}

func TestEngineSnapshotRotsOldRefs(t *testing.T) {
	fb := &fakeBackend{appsResult: []proto.CuApp{{Pid: 1, Title: "app"}}}
	e := newEngine(nil, fb, nil, 0, false)
	e.handle(mustFrame(t, proto.CuTypeSnapshot, proto.CuSnapshot{}))
	e.handle(mustFrame(t, proto.CuTypeSnapshot, proto.CuSnapshot{}))
	// 第二次快照后旧 ref e1 必须失效(换代语义)。
	resp := e.handle(mustFrame(t, proto.CuTypeAct, proto.CuAct{Ref: "e1", Action: "click"}))
	_, payload := frameType(t, marshalResp(t, resp))
	var res proto.CuResult
	if err := json.Unmarshal(payload, &res); err != nil {
		t.Fatal(err)
	}
	if res.Ok || res.Code != proto.CuCodeNotFound {
		t.Fatalf("want not-found, got %+v", res)
	}
}

func TestEngineBudgetTruncates(t *testing.T) {
	fb := &fakeBackend{appsResult: []proto.CuApp{{Pid: 1, Title: "app"}}}
	e := newEngine(nil, fb, nil, 0, false)
	resp := e.handle(mustFrame(t, proto.CuTypeSnapshot, proto.CuSnapshot{Budget: 2}))
	_, payload := frameType(t, marshalResp(t, resp))
	var tree proto.CuTree
	if err := json.Unmarshal(payload, &tree); err != nil {
		t.Fatal(err)
	}
	// budget=2:根 + 1 个子(fake walk 造 2 子,第 2 个截断)。
	if !tree.Truncated {
		t.Fatal("want truncated")
	}
	if n := countNodes(tree.Apps[0].Root); n != 2 {
		t.Fatalf("nodes = %d", n)
	}
}

func TestEngineInitErrOffline(t *testing.T) {
	e := newEngine(nil, &fakeBackend{}, errors.New("no uia"), 0, false)
	resp := e.handle(mustFrame(t, proto.CuTypeSnapshot, proto.CuSnapshot{}))
	_, payload := frameType(t, marshalResp(t, resp))
	var ce proto.CuError
	if err := json.Unmarshal(payload, &ce); err != nil {
		t.Fatal(err)
	}
	if ce.Code != proto.CuCodeEngineOffline {
		t.Fatalf("code = %s", ce.Code)
	}
}

func countNodes(n *proto.CuElement) int {
	if n == nil {
		return 0
	}
	c := 1
	for _, ch := range n.Children {
		c += countNodes(ch)
	}
	return c
}

func marshalResp(t *testing.T, f *proto.CuFrame) json.RawMessage {
	t.Helper()
	b, err := json.Marshal(f)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// ---- 管道服务循环回环测试(net.Pipe,镜像 shellhost 集成测试形态) ----

func TestServeConnHandshakeAndRoundtrip(t *testing.T) {
	client, server := net.Pipe()
	go func() {
		fb := &fakeBackend{appsResult: []proto.CuApp{{Pid: 1, Title: "app"}}}
		// backendErr 为 nil(fake);真实 windows 后端在 serveConn 同
		// 线程初始化——测试直接注入替身。
		if err := serveConn(server, []byte("0123456789abcdef0123456789abcdef"), fb, nil); err != nil {
			t.Logf("serve ended: %v", err)
		}
	}()

	// 客户端:握手(镜像 coreclient.Dial 时序)。
	secret := []byte("0123456789abcdef0123456789abcdef")
	nonce := ipc.NewNonce()
	if err := ipc.WriteFrame(client, &ipc.Frame{MessageType: ipc.MsgHello, Payload: ipc.EncodeHello(1, nonce)}); err != nil {
		t.Fatal(err)
	}
	f, err := ipc.ReadFrame(client)
	if err != nil {
		t.Fatal(err)
	}
	if f.MessageType != ipc.MsgHelloProof {
		t.Fatalf("type = %#x", f.MessageType)
	}
	_, serverNonce, proof, err := ipc.DecodeHelloProof(f.Payload)
	if err != nil {
		t.Fatal(err)
	}
	if !ipc.VerifyProof(secret, nonce, proof) {
		t.Fatal("server proof rejected")
	}
	if err := ipc.WriteFrame(client, &ipc.Frame{MessageType: ipc.MsgProof, Payload: ipc.EncodeProof(ipc.Proof(secret, serverNonce))}); err != nil {
		t.Fatal(err)
	}

	// 配置帧 + 快照请求。
	cfg, _ := json.Marshal(cuConfig{Budget: 10})
	if err := ipc.WriteFrame(client, &ipc.Frame{MessageType: msgCuConfig, Payload: cfg}); err != nil {
		t.Fatal(err)
	}
	req, _ := json.Marshal(proto.CuFrame{Type: proto.CuTypeSnapshot, Payload: []byte(`{}`)})
	if err := ipc.WriteFrame(client, &ipc.Frame{MessageType: msgCuRequest, RequestID: 7, Payload: req}); err != nil {
		t.Fatal(err)
	}
	resp, err := ipc.ReadFrame(client)
	if err != nil {
		t.Fatal(err)
	}
	if resp.MessageType != msgCuResponse || resp.RequestID != 7 {
		t.Fatalf("resp = %+v", resp)
	}
	var env proto.CuFrame
	if err := json.Unmarshal(resp.Payload, &env); err != nil {
		t.Fatal(err)
	}
	if env.Type != proto.CuTypeTree {
		t.Fatalf("env type = %s", env.Type)
	}
	client.Close()
}
