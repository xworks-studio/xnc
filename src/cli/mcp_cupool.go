// mcp_cupool.go — 有状态 Computer-Use 会话池（并发安全、空闲回收、防在途误关）。
package main

import (
	"fmt"
	"io"
	"sync"
	"time"

	"github.com/coder/websocket"

	"xnc/proto"
)

const (
	mcpCUIdleDefault = 5 * time.Minute
	mcpCUCallTimeout = 60 * time.Second
)

type cuPoolKey struct {
	nodeID      string
	globalInput bool
}

type cuPoolEntry struct {
	key         cuPoolKey
	nodeLabel   string
	ws          *websocket.Conn
	cu          *cuClient
	budget      int
	hasSnapshot bool
	lastUsed    time.Time
	inFlight    int
	opMu        sync.Mutex
}

type cuSessionPool struct {
	mu          sync.Mutex
	sessions    map[cuPoolKey]*cuPoolEntry
	activeKey   map[string]cuPoolKey
	idleTimeout time.Duration
	errOut      io.Writer
	stopCh      chan struct{}
	stopOnce    sync.Once
}

func newCUSessionPool(idleTimeout time.Duration, errOut io.Writer) *cuSessionPool {
	if idleTimeout <= 0 {
		idleTimeout = mcpCUIdleDefault
	}
	p := &cuSessionPool{
		sessions:    make(map[cuPoolKey]*cuPoolEntry),
		activeKey:   make(map[string]cuPoolKey),
		idleTimeout: idleTimeout,
		errOut:      errOut,
		stopCh:      make(chan struct{}),
	}
	go p.reapLoop()
	return p
}

func (p *cuSessionPool) reapLoop() {
	interval := p.idleTimeout / 2
	if interval > 30*time.Second {
		interval = 30 * time.Second
	}
	if interval < 10*time.Millisecond {
		interval = 10 * time.Millisecond
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-p.stopCh:
			return
		case <-ticker.C:
			p.reapIdle()
		}
	}
}

func (p *cuSessionPool) reapIdle() {
	now := time.Now()
	var expired []*cuPoolEntry
	p.mu.Lock()
	for k, e := range p.sessions {
		if e.inFlight == 0 && now.Sub(e.lastUsed) >= p.idleTimeout {
			delete(p.sessions, k)
			if ak, ok := p.activeKey[k.nodeID]; ok && ak == k {
				delete(p.activeKey, k.nodeID)
			}
			expired = append(expired, e)
		}
	}
	p.mu.Unlock()
	for _, e := range expired {
		_ = e.ws.CloseNow()
		if p.errOut != nil {
			fmt.Fprintf(p.errOut, "xnc mcp: closed idle CU session for node %s (globalInput=%v)\n",
				e.key.nodeID, e.key.globalInput)
		}
	}
}

func (p *cuSessionPool) acquireExisting(key cuPoolKey) *cuPoolEntry {
	p.mu.Lock()
	defer p.mu.Unlock()
	e, ok := p.sessions[key]
	if !ok {
		return nil
	}
	e.inFlight++
	e.lastUsed = time.Now()
	return e
}

// acquireActiveForAct 在同一把锁下返回 entry 与 hasSnapshot，消除并发数据竞争。
func (p *cuSessionPool) acquireActiveForAct(nodeID, method string) (*cuPoolEntry, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	pick := func(e *cuPoolEntry) (*cuPoolEntry, bool) {
		e.inFlight++
		e.lastUsed = time.Now()
		return e, e.hasSnapshot
	}
	if method == "global" {
		if e, ok := p.sessions[cuPoolKey{nodeID: nodeID, globalInput: true}]; ok {
			return pick(e)
		}
	}
	if ak, ok := p.activeKey[nodeID]; ok {
		if e, exists := p.sessions[ak]; exists {
			return pick(e)
		}
	}
	for _, gi := range []bool{false, true} {
		if e, ok := p.sessions[cuPoolKey{nodeID: nodeID, globalInput: gi}]; ok {
			return pick(e)
		}
	}
	return nil, false
}

func (p *cuSessionPool) openAndRegister(cl *Client, ref nodeRef, budget int, globalInput bool) (*cuPoolEntry, *proto.APIError) {
	body := map[string]any{}
	if budget > 0 {
		body["budget"] = budget
	}
	if globalInput {
		body["globalInput"] = true
	}
	ws, apiErr := cl.OpenSession(ref.ID, "computer-use", body)
	if apiErr != nil {
		return nil, apiErr
	}
	key := cuPoolKey{nodeID: ref.ID, globalInput: globalInput}
	entry := &cuPoolEntry{
		key:       key,
		nodeLabel: ref.Label(),
		ws:        ws,
		cu:        &cuClient{ws: ws},
		budget:    budget,
		lastUsed:  time.Now(),
		inFlight:  1,
	}

	var closeOld *cuPoolEntry
	p.mu.Lock()
	if old, ok := p.sessions[key]; ok {
		// 仅当旧会话无在途操作时立即关闭；有在途操作则由其 release 负责收尾。
		if old.inFlight == 0 {
			closeOld = old
		}
	}
	p.sessions[key] = entry
	p.activeKey[ref.ID] = key
	p.mu.Unlock()

	if closeOld != nil {
		_ = closeOld.ws.CloseNow()
	}
	return entry, nil
}

func (p *cuSessionPool) release(e *cuPoolEntry, markSnapshot, evict bool) {
	shouldClose := false
	p.mu.Lock()
	if e.inFlight > 0 {
		e.inFlight--
	}
	e.lastUsed = time.Now()
	cur, inMap := p.sessions[e.key]
	if markSnapshot && inMap && cur == e {
		e.hasSnapshot = true
		p.activeKey[e.key.nodeID] = e.key
	}
	if evict {
		if inMap && cur == e {
			delete(p.sessions, e.key)
		}
		if ak, ok := p.activeKey[e.key.nodeID]; ok && ak == e.key && (!inMap || cur == e) {
			delete(p.activeKey, e.key.nodeID)
		}
		shouldClose = true
	} else if e.inFlight == 0 && (!inMap || cur != e) {
		// 已被新会话替换且在途请求归零：关闭旧连接。
		shouldClose = true
	}
	p.mu.Unlock()
	if shouldClose {
		_ = e.ws.CloseNow()
	}
}

func (p *cuSessionPool) closeNode(nodeID string) int {
	var toClose []*cuPoolEntry
	p.mu.Lock()
	for k, e := range p.sessions {
		if k.nodeID == nodeID || e.nodeLabel == nodeID {
			delete(p.sessions, k)
			toClose = append(toClose, e)
		}
	}
	delete(p.activeKey, nodeID)
	for _, e := range toClose {
		delete(p.activeKey, e.key.nodeID)
	}
	p.mu.Unlock()
	for _, e := range toClose {
		_ = e.ws.CloseNow()
	}
	return len(toClose)
}

func (p *cuSessionPool) CloseAll() {
	p.stopOnce.Do(func() {
		close(p.stopCh)
	})
	var all []*cuPoolEntry
	p.mu.Lock()
	for k, e := range p.sessions {
		delete(p.sessions, k)
		all = append(all, e)
	}
	clear(p.activeKey)
	p.mu.Unlock()
	for _, e := range all {
		_ = e.ws.CloseNow()
	}
}
