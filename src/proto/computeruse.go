package proto

import "encoding/json"

// computer-use 会话（2026-11-13 原生设计,docs/superpowers/specs/
// 2026-11-13-native-computer-use-design.md）:AI/脚本以元素语义枚举与
// 操作节点 GUI(Windows UIA,非侵入优先)。本文件定义会话 kind、Params
// 与 WS text 帧的信封/载荷——agent 侧 xnc-uia 引擎(src/uiahost)与
// CLI(src/cli cmd_cu.go)共用同一序列化;server 对载荷不透明(数据腿
// 走 relay sdata,与 exec/shell 同路径)。

// KindComputerUse 计算机使用会话。Linux 恒回 CU_UNSUPPORTED(对齐
// desktop refused 模式,待 AT-SPI 立项)。
const KindComputerUse = "computer-use"

// ComputerUseParams 会话 Params 的 computer-use 形态。
type ComputerUseParams struct {
	// Budget 元素树预算上限(节点数;0 = 引擎默认 1200)。
	Budget int `json:"budget,omitempty"`
	// GlobalInput 显式请求真实输入路径(SendInput)。默认 false;节点侧
	// 还须机器环境 XNC_CU_GLOBAL_INPUT=1 双门禁(spec §11),单侧无效。
	GlobalInput bool `json:"globalInput,omitempty"`
}

// CU 会话 text 帧的统一信封(镜像控制面 Message 的 {type,payload} 形态;
// CU 双向多消息类型,必须自描述)。
type CuFrame struct {
	Type    string          `json:"type"`
	Payload json.RawMessage `json:"payload,omitempty"`
}

// CU 消息类型(Type 常量)。
const (
	CuTypeSnapshot = "CU_SNAPSHOT" // client→agent:请求元素树快照
	CuTypeTree     = "CU_TREE"     // agent→client:快照结果
	CuTypeAct      = "CU_ACT"      // client→agent:元素操作
	CuTypeResult   = "CU_RESULT"   // agent→client:操作结果
	CuTypeError    = "CU_ERROR"    // agent→client:会话级错误(引擎死亡等)
)

// CU 稳定拒绝/错误码(CuResult.Code / CuError.Code;agent 会话级拒绝经
// SESSION_REFUSED 的 Code 走既有 CodeKindUnsupported 等,不在此列)。
const (
	CuCodeStaleRef          = "CU_STALE_REF"          // ref 失效:元素移动/被替换,须重新 snapshot
	CuCodePasswordField     = "CU_PASSWORD_FIELD"     // 密码元素红线:拒绝输入/设值(spec §11.4)
	CuCodePatternUnsupported = "CU_PATTERN_UNSUPPORTED" // 目标无所需 UIA Pattern 且消息路径不适用
	CuCodeNoFocus           = "CU_NO_FOCUS"           // 键入路径找不到唯一焦点/目标控件
	CuCodeGlobalDisabled   = "CU_GLOBAL_INPUT_DISABLED" // 真实输入未过双门禁
	CuCodeHighIntegrity    = "CU_HIGH_INTEGRITY"     // 提权目标窗口,UIA 固有边界(spec §6.3)
	CuCodeEngineOffline    = "CU_ENGINE_OFFLINE"     // xnc-uia 引擎进程死亡
	CuCodeNoActiveSession  = "CU_NO_ACTIVE_SESSION"  // 控制台无用户登录(START_TOOL 透传)
	CuCodeSessionMismatch  = "CU_SESSION_MISMATCH"   // WTS 会话不匹配(START_TOOL 透传)
	CuCodeUnsupported      = "CU_UNSUPPORTED"        // 平台不支持(Linux 等)
	CuCodeBadRequest       = "CU_BAD_REQUEST"        // 帧结构/参数不合法
	CuCodeNotFound         = "CU_NOT_FOUND"          // ref 不在当前快照内
	CuCodeInternal         = "CU_INTERNAL"           // 引擎内部错误(UIA 调用失败等)
)

// CuSnapshot CU_SNAPSHOT 载荷:请求元素树。Scope "apps" = 仅窗口清单
// (浅快照);"all" = 全树。Pid 非零时限定该进程的窗口。
type CuSnapshot struct {
	Scope  string `json:"scope,omitempty"` // "apps" | "all"(缺省 all)
	Pid    uint32 `json:"pid,omitempty"`
	Budget int    `json:"budget,omitempty"` // 覆盖会话 Budget(节点数上限)
}

// CuTree CU_TREE 载荷:快照结果。Apps 顶层 = 顶层应用窗口;Elements 为
// 每窗口的控件树(ControlView)。Seq 为快照序号——所有 ref 绑定该序号,
// 引擎收到新 snapshot 即整体换代表(旧 ref 全部失效)。
type CuTree struct {
	Seq       uint32    `json:"seq"`
	Truncated bool      `json:"truncated,omitempty"`
	Apps      []CuApp   `json:"apps"`
}

// CuApp 一个顶层应用窗口(进程粒度聚合)。
type CuApp struct {
	Pid    uint32      `json:"pid"`
	Name   string      `json:"name,omitempty"`   // 进程映像名
	Title  string      `json:"title,omitempty"`  // 窗口标题
	Hwnd   uint64      `json:"hwnd,omitempty"`
	Rect   [4]int      `json:"rect"`             // 逻辑像素 [l,t,r,b]([0,0,0,0]=无 HWND 元素,语义未知)
	Root   *CuElement  `json:"root,omitempty"`   // Scope=all 时携带窗口元素树根
}

// CuElement 元素树节点。Ref 为引擎生成的不透明句柄(快照作用域内唯一,
// 绑定 RuntimeId+缓存几何;act 前引擎重验,失效回 CU_STALE_REF)。
// Password 元素(UIA IsPassword)value 恒为 "<redacted>",act 拒绝。
type CuElement struct {
	Ref      string        `json:"ref"`
	Role     string        `json:"role,omitempty"`     // 控件类型名(Button/Edit/…)
	Name     string        `json:"name,omitempty"`
	Value    string        `json:"value,omitempty"`
	Rect     [4]int        `json:"rect"`               // 逻辑像素(屏幕坐标;定长数组 omitempty 无效,故不带)
	Enabled  *bool         `json:"enabled,omitempty"`
	Password bool          `json:"password,omitempty"`
	Patterns []string      `json:"patterns,omitempty"` // 可用 Pattern 名(invoke/value)
	Children []*CuElement  `json:"children,omitempty"`
}

// CuAct CU_ACT 载荷:对 ref 的一个操作。动作集与输入阶梯见 spec §5.3;
// MVP 实现 click / type_text / press_key,其余回 CU_BAD_REQUEST。
type CuAct struct {
	Ref    string `json:"ref"`
	Action string `json:"action"` // click|type_text|press_key
	// TypeText:要输入的文本(type_text)。
	Text string `json:"text,omitempty"`
	// Key:键名或组合(press_key,"enter"/"ctrl+a";组合经窗口消息会退
	// 化为逐键,引擎直接拒绝并要求 method:"global")。
	Key string `json:"key,omitempty"`
	// Method:"auto"(缺省,非侵入阶梯)|"global"(真实 SendInput,双门禁)。
	Method string `json:"method,omitempty"`
	// Clicks:click 动作的次数(1-3,默认 1)。
	Clicks int `json:"clicks,omitempty"`
}

// CuResult CU_RESULT 载荷。Ok=false 时 Code 为稳定拒绝码;Detail 为人读
// 诊断(不承诺稳定性)。
type CuResult struct {
	Ref    string `json:"ref,omitempty"`
	Action string `json:"action,omitempty"`
	Ok     bool   `json:"ok"`
	Code   string `json:"code,omitempty"`
	Detail string `json:"detail,omitempty"`
}

// CuError CU_ERROR 载荷:会话级错误(引擎崩溃/管道断/UIA 初始化失败)。
// 发出后会话即不可用,client 应关闭重开。
type CuError struct {
	Code   string `json:"code"`
	Detail string `json:"detail,omitempty"`
}

// NewCuFrame 构造 CU 信封(payload 为载荷对象)。
func NewCuFrame(t string, payload any) (*CuFrame, error) {
	raw, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	return &CuFrame{Type: t, Payload: raw}, nil
}
