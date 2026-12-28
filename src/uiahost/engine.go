// engine.go — CU 引擎核心:ref 表 + 快照/操作分发(平台无关,backend
// 接口注入;Windows 实现见 uia_windows.go,测试用 fakeBackend)。
//
// ref 语义(spec §5.2):ref 绑定 backend 元素句柄 + 快照期 RuntimeId +
// 缓存几何;新 CU_SNAPSHOT 整体换代表(旧 ref 全失效);CU_ACT 前经
// backend.verify 重读身份+几何,漂移/不可读 → CU_STALE_REF。句柄不进
// proto 树(CuElement 是纯 JSON 面)——backend 在枚举时经 reg 回调向
// 引擎注册句柄并领取 ref 字符串,写回节点。
package main

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"sync"

	"xnc/proto"
)

// backend 是平台 UIA(或桩)后端。所有方法在服务循环 goroutine(已
// LockOSThread)上串行调用——实现无需自锁。
type backend interface {
	// apps 浅枚举顶层窗口(scope="apps" 与全量快照共用的窗口层)。
	apps(pid uint32) ([]proto.CuApp, error)
	// walk 展开单窗口元素树(physical→logical 换算由实现负责);每个
	// 产出的节点必须经 reg 注册领取 ref。remaining 是**快照全局**剩余
	// 节点额度(spec §5.1:预算按快照计,不按窗口),walk 就地扣减;
	// 耗尽/读取失败截断并置 truncated。
	walk(app proto.CuApp, remaining *int, reg refRegister) (root *proto.CuElement, truncated bool, err error)
	// verify 重读句柄的 RuntimeId 与当前几何(physical px),供失效
	// 纪律比对。元素消失/不可读 → error(引擎译 CU_STALE_REF)。
	verify(h any) (rid string, rect [4]int, hwnd uint64, err error)
	// act 对已过 verify 的句柄执行操作。返回 CU_RESULT(Code 为空 =
	// 成功)。密码红线/键名解析/输入阶梯在实现内(平台语义)。
	act(h any, cached cuRefEntry, a proto.CuAct, globalAllowed bool) proto.CuResult
	// dispose 释放句柄(快照换代时批量调用)。
	dispose(h any)
}

// refRegister backend → 引擎的句柄注册回调:返回分配的 ref 字符串
// (backend 写入 CuElement.Ref)。
type refRegister func(h any, rid string, rect [4]int, hwnd uint64) string

// cuRefEntry ref 表项:句柄 + 快照期身份缓存。
type cuRefEntry struct {
	handle any
	rid    string // RuntimeId 稳定串化(如 "42/17/3")
	rect   [4]int // 快照期几何(physical px,比对用)
	hwnd   uint64
}

// engine CU 会话引擎(一管道连接一实例;服务循环串行调用,锁仅防御
// 未来并发帧)。
type engine struct {
	log     *slog.Logger
	backend backend
	// initErr 非 nil = 后端初始化失败(非 Windows 桩/UIA 不可用):
	// 一切请求回 CU_ERROR CU_ENGINE_OFFLINE。
	initErr error

	mu      sync.Mutex
	seq     uint32 // 快照序号(0 起递增)
	nextRef int
	refs    map[string]cuRefEntry
	budget  int
	globalOK bool // 真实输入双门禁的节点侧旋钮(机器环境 XNC_CU_GLOBAL_INPUT)
}

const defaultBudget = 1200

func newEngine(log *slog.Logger, b backend, initErr error, budget int, globalOK bool) *engine {
	if log == nil {
		log = slog.Default() // 防测试注入 nil 后 walk 告警路径 panic
	}
	if budget <= 0 {
		budget = defaultBudget
	}
	return &engine{log: log, backend: b, initErr: initErr,
		refs: map[string]cuRefEntry{}, budget: budget, globalOK: globalOK}
}

// handle 处理一条 CU 帧,返回应答帧(nil = 无法应答)。
func (e *engine) handle(frame json.RawMessage) *proto.CuFrame {
	var env proto.CuFrame
	if err := json.Unmarshal(frame, &env); err != nil {
		return errFrame(proto.CuCodeBadRequest, "malformed frame: "+err.Error())
	}
	switch env.Type {
	case proto.CuTypeSnapshot:
		var s proto.CuSnapshot
		if len(env.Payload) > 0 {
			if err := json.Unmarshal(env.Payload, &s); err != nil {
				return errFrame(proto.CuCodeBadRequest, "bad snapshot payload: "+err.Error())
			}
		}
		return e.snapshot(s)
	case proto.CuTypeAct:
		var a proto.CuAct
		if err := json.Unmarshal(env.Payload, &a); err != nil {
			return errFrame(proto.CuCodeBadRequest, "bad act payload: "+err.Error())
		}
		return e.act(a)
	default:
		return errFrame(proto.CuCodeBadRequest, fmt.Sprintf("unknown CU type %q", env.Type))
	}
}

// snapshot 无条件换代 ref 表(任何 scope):apps 形态不展开元素树、
// CuApp 层不带 ref——旧 ref 一律失效,对窗口本体的操作走全树形态。
func (e *engine) snapshot(s proto.CuSnapshot) *proto.CuFrame {
	if e.initErr != nil {
		return errFrame(proto.CuCodeEngineOffline, e.initErr.Error())
	}
	budget := e.budget
	if s.Budget > 0 && s.Budget < budget {
		budget = s.Budget
	}
	apps, err := e.backend.apps(s.Pid)
	if err != nil {
		return errFrame(proto.CuCodeInternal, "enumerate windows: "+err.Error())
	}

	// 换代:整体清表(旧 ref 全失效,spec §5.2)。
	e.mu.Lock()
	for _, r := range e.refs {
		e.backend.dispose(r.handle)
	}
	e.refs = map[string]cuRefEntry{}
	e.seq++
	seq := e.seq
	e.mu.Unlock()

	scope := s.Scope
	if scope == "" {
		scope = "all"
	}
	tree := proto.CuTree{Seq: seq, Apps: apps}
	if tree.Apps == nil {
		tree.Apps = []proto.CuApp{} // 恒序列化为 [],防 JS 消费端 null 炸
	}
	truncated := false
	if scope == "all" {
		for i := range tree.Apps {
			if budget <= 0 {
				truncated = true
				break
			}
			root, trunc, werr := e.backend.walk(tree.Apps[i], &budget, e.register)
			if werr != nil {
				// 单窗口失败不毁整张快照:窗口层保留,树缺省。
				e.log.Warn("cu: walk failed", "pid", tree.Apps[i].Pid, "err", werr)
				continue
			}
			truncated = truncated || trunc
			if root != nil {
				tree.Apps[i].Root = root
			}
		}
	}
	tree.Truncated = truncated
	f, err := proto.NewCuFrame(proto.CuTypeTree, tree)
	if err != nil {
		return errFrame(proto.CuCodeInternal, err.Error())
	}
	return f
}

// close 释放全部注册句柄(连接结束调用;跨连接累积 COM 引用审查 P2)。
func (e *engine) close() {
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, r := range e.refs {
		e.backend.dispose(r.handle)
	}
	e.refs = map[string]cuRefEntry{}
}

// register backend 句柄注册(ref 分配器;服务循环串行调用)。
func (e *engine) register(h any, rid string, rect [4]int, hwnd uint64) string {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.nextRef++
	ref := fmt.Sprintf("e%d", e.nextRef)
	e.refs[ref] = cuRefEntry{handle: h, rid: rid, rect: rect, hwnd: hwnd}
	return ref
}

// act 失效纪律 + 分发(spec §5.2/§5.3)。
func (e *engine) act(a proto.CuAct) *proto.CuFrame {
	if e.initErr != nil {
		return errFrame(proto.CuCodeEngineOffline, e.initErr.Error())
	}
	switch a.Action {
	case "click", "type_text", "press_key":
	default:
		return resultFrame(a, proto.CuResult{Ok: false, Code: proto.CuCodeBadRequest,
			Detail: "unsupported action (MVP: click|type_text|press_key)"})
	}
	if a.Ref == "" {
		return resultFrame(a, proto.CuResult{Ok: false, Code: proto.CuCodeBadRequest, Detail: "ref required"})
	}
	e.mu.Lock()
	entry, ok := e.refs[a.Ref]
	e.mu.Unlock()
	if !ok {
		return resultFrame(a, proto.CuResult{Ok: false, Code: proto.CuCodeNotFound,
			Detail: "ref not in current snapshot (re-snapshot required)"})
	}
	// 三重前置核验:RuntimeId 一致 + 几何漂移 ≤ 8px + hwnd 未变
	// (spec §5.2,OCU windows-input.md discipline)。
	rid, rect, hwnd, err := e.backend.verify(entry.handle)
	if err != nil {
		return resultFrame(a, proto.CuResult{Ok: false, Code: proto.CuCodeStaleRef,
			Detail: "element unavailable: " + err.Error()})
	}
	if rid != entry.rid {
		return resultFrame(a, proto.CuResult{Ok: false, Code: proto.CuCodeStaleRef,
			Detail: "runtime id changed (element replaced)"})
	}
	if hwnd != entry.hwnd {
		return resultFrame(a, proto.CuResult{Ok: false, Code: proto.CuCodeStaleRef,
			Detail: "native window handle changed"})
	}
	for i := 0; i < 4; i++ {
		if abs(rect[i]-entry.rect[i]) > 8 {
			return resultFrame(a, proto.CuResult{Ok: false, Code: proto.CuCodeStaleRef,
				Detail: fmt.Sprintf("geometry drifted: cached %v now %v", entry.rect, rect)})
		}
	}
	res := e.backend.act(entry.handle, entry, a, e.globalOK)
	res.Ref, res.Action = a.Ref, a.Action
	return resultFrame(a, res)
}

func abs(v int) int {
	if v < 0 {
		return -v
	}
	return v
}

func errFrame(code, detail string) *proto.CuFrame {
	f, err := proto.NewCuFrame(proto.CuTypeError, proto.CuError{Code: code, Detail: detail})
	if err != nil {
		return nil
	}
	return f
}

func resultFrame(a proto.CuAct, res proto.CuResult) *proto.CuFrame {
	f, err := proto.NewCuFrame(proto.CuTypeResult, res)
	if err != nil {
		return errFrame(proto.CuCodeInternal, err.Error())
	}
	return f
}
