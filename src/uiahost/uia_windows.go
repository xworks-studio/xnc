//go:build windows

// uia_windows.go — Windows UIA COM 后端。
//
// COM 绑定按 Windows SDK UIAutomationClient.h 手工镜像最小虚表子集
// (槽位 = 声明顺序,IUnknown 占 0-2;来源版本 10.0.10240.0,UIA COM
// 虚表自 Vista 未变)。经典 IUIAutomation 无 ElementFromRuntimeId:失效
// 纪律(spec §5.2)按 OCU discipline 落地 = 持元素指针重读 RuntimeId+
// 几何与快照缓存比对。
//
// 线程模型:全部调用来自 serveConn 的 LockOSThread 线程(STA)。
package main

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unsafe"

	"github.com/go-ole/go-ole"
	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"

	"xnc/proto"
)

// ---- CLSID / IID(UIAutomationClient.h) ----

var (
	clsidCUIAutomation = &ole.GUID{Data1: 0xFF48DBA4, Data2: 0x60EF, Data3: 0x4201,
		Data4: [8]byte{0xAA, 0x87, 0x54, 0x10, 0x3E, 0xEF, 0x59, 0x4E}}
	iidIUIAutomation = &ole.GUID{Data1: 0x30CBE57D, Data2: 0xD9D0, Data3: 0x452A,
		Data4: [8]byte{0xAB, 0x13, 0x7A, 0xC5, 0xAC, 0x48, 0x25, 0xEE}}
)

// ---- 属性/Pattern ID(UIAutomationClient.h) ----

const (
	uiaPatternInvoke = 10000
	uiaPatternValue  = 10002
)

// 控件类型 ID → 语义名(UIAutomationClient.h 50000..50040)。
var controlTypeNames = map[int32]string{
	50000: "Button", 50001: "Calendar", 50002: "CheckBox", 50003: "ComboBox",
	50004: "Edit", 50005: "Hyperlink", 50006: "Image", 50007: "ListItem",
	50008: "List", 50009: "Menu", 50010: "MenuBar", 50011: "MenuItem",
	50012: "ProgressBar", 50013: "RadioButton", 50014: "ScrollBar",
	50015: "Slider", 50016: "Spinner", 50017: "StatusBar", 50018: "Tab",
	50019: "TabItem", 50020: "Text", 50021: "ToolBar", 50022: "ToolTip",
	50023: "Tree", 50024: "TreeItem", 50025: "Custom", 50026: "Group",
	50027: "Thumb", 50028: "DataGrid", 50029: "DataItem", 50030: "Document",
	50031: "SplitButton", 50032: "Window", 50033: "Pane", 50034: "Header",
	50035: "HeaderItem", 50036: "Table", 50037: "TitleBar", 50038: "Separator",
	50039: "SemanticZoom", 50040: "AppBar",
}

// ---- COM 包装(最小子集;槽位经偏移取,避免完整 vtable 结构漂移) ----

type uiaAutomation struct{ unk *ole.IUnknown }

// ---- 类型化虚表 + 内联调用(槽位 = UIAutomationClient.h 声明顺序;
// 指针参数一律在 SyscallN 表达式内联转换——syscall pointer 规则) ----


type uiaElement struct{ unk *ole.IUnknown }

type uiaAutomationVtbl struct {
	QI, AddRef, Release                                 uintptr // 0-2
	CompareElements, CompareRuntimeIds                  uintptr // 3-4
	GetRootElement, ElementFromHandle                   uintptr // 5-6
	ElementFromPoint, GetFocusedElement                 uintptr // 7-8
	GetRootElementBuildCache, ElementFromHandleBuildCache uintptr // 9-10
	ElementFromPointBuildCache, GetFocusedElementBuildCache uintptr // 11-12
	CreateTreeWalker, GetControlViewWalker              uintptr // 13-14
	_                                                   [26]uintptr // 15-40(未用)
}

type elementVtbl struct {
	QI, AddRef, Release                    uintptr // 0-2
	SetFocus                               uintptr // 3
	GetRuntimeId                           uintptr // 4
	FindFirst, FindAll                     uintptr // 5-6
	FindFirstBuildCache, FindAllBuildCache uintptr // 7-8
	BuildUpdatedCache                      uintptr // 9
	GetCurrentPropertyValue, GetCurrentPropertyValueEx uintptr // 10-11
	GetCachedPropertyValue, GetCachedPropertyValueEx uintptr // 12-13
	GetCurrentPatternAs, GetCachedPatternAs           uintptr // 14-15
	GetCurrentPattern, GetCachedPattern               uintptr // 16-17
	GetCachedParent, GetCachedChildren                uintptr // 18-19
	get_CurrentProcessId                               uintptr // 20
	get_CurrentControlType                              uintptr // 21
	get_CurrentLocalizedControlType                     uintptr // 22
	get_CurrentName                                     uintptr // 23
	get_CurrentAcceleratorKey, get_CurrentAccessKey    uintptr // 24-25
	get_CurrentHasKeyboardFocus, get_CurrentIsKeyboardFocusable uintptr // 26-27
	get_CurrentIsEnabled                                uintptr // 28
	get_CurrentAutomationId                             uintptr // 29
	get_CurrentClassName                                uintptr // 30
	get_CurrentHelpText, get_CurrentCulture             uintptr // 31-32
	get_CurrentIsControlElement, get_CurrentIsContentElement uintptr // 33-34
	get_CurrentIsPassword                               uintptr // 35
	get_CurrentNativeWindowHandle                       uintptr // 36
	get_CurrentItemType, get_CurrentIsOffscreen        uintptr // 37-38
	get_CurrentOrientation, get_CurrentFrameworkId     uintptr // 39-40
	get_CurrentIsRequiredForForm, get_CurrentItemStatus uintptr // 41-42
	get_CurrentBoundingRectangle                        uintptr // 43
}

// walkerVtbl 亦用作 pattern 虚表解释(Invoke/SetValue 都在槽 3,
// CurrentValue 在槽 4——最小解释,避免再造三个单方法结构)。
type walkerVtbl struct {
	QI, AddRef, Release       uintptr // 0-2
	Slot3                     uintptr // 3(walker=GetParentElement / Invoke=Invoke / Value=SetValue)
	Slot4                     uintptr // 4(walker=GetFirstChildElement / Value=CurrentValue)
	Slot5, Slot6              uintptr // 5/6(walker=GetLastChild/GetNextSibling)
}

func (v *uiaAutomation) vt() *uiaAutomationVtbl { return (*uiaAutomationVtbl)(unsafe.Pointer(v.unk.RawVTable)) }
func (v *uiaElement) evt() *elementVtbl         { return (*elementVtbl)(unsafe.Pointer(v.unk.RawVTable)) }
func (v *uiaElement) pvt() *walkerVtbl          { return (*walkerVtbl)(unsafe.Pointer(v.unk.RawVTable)) }

func (v *uiaElement) release() {
	_, _, _ = syscall.SyscallN(v.evt().Release, uintptr(unsafe.Pointer(v.unk)))
}

func (v *uiaElement) strProp(fn uintptr, what string) (string, error) {
	var b *uint16
	hr, _, _ := syscall.SyscallN(fn, uintptr(unsafe.Pointer(v.unk)), uintptr(unsafe.Pointer(&b)))
	if hr != 0 {
		return "", fmt.Errorf("%s hr=0x%08x", what, hr)
	}
	if b == nil {
		return "", nil
	}
	defer sysFreeString(b)
	return bstrToString(b), nil
}

func (v *uiaElement) i32Prop(fn uintptr, what string) (int32, error) {
	var n int32
	hr, _, _ := syscall.SyscallN(fn, uintptr(unsafe.Pointer(v.unk)), uintptr(unsafe.Pointer(&n)))
	if hr != 0 {
		return 0, fmt.Errorf("%s hr=0x%08x", what, hr)
	}
	return n, nil
}

func (v *uiaElement) boolProp(fn uintptr, what string) (bool, error) {
	var b int32 // BOOL
	hr, _, _ := syscall.SyscallN(fn, uintptr(unsafe.Pointer(v.unk)), uintptr(unsafe.Pointer(&b)))
	if hr != 0 {
		return false, fmt.Errorf("%s hr=0x%08x", what, hr)
	}
	return b != 0, nil
}

func (v *uiaElement) rect() ([4]int, error) {
	var r struct{ L, T, R, B int32 } // tagRECT(物理像素)
	hr, _, _ := syscall.SyscallN(v.evt().get_CurrentBoundingRectangle, uintptr(unsafe.Pointer(v.unk)), uintptr(unsafe.Pointer(&r)))
	if hr != 0 {
		return [4]int{}, fmt.Errorf("CurrentBoundingRectangle hr=0x%08x", hr)
	}
	return [4]int{int(r.L), int(r.T), int(r.R), int(r.B)}, nil
}

func (v *uiaElement) runtimeId() (string, error) {
	var sa unsafe.Pointer // SAFEARRAY*(VT_I4)
	hr, _, _ := syscall.SyscallN(v.evt().GetRuntimeId, uintptr(unsafe.Pointer(v.unk)), uintptr(unsafe.Pointer(&sa)))
	if hr != 0 {
		return "", fmt.Errorf("GetRuntimeId hr=0x%08x", hr)
	}
	return safeArrayIntString(sa)
}

func (v *uiaElement) hwnd() (uint64, uintptr, error) {
	var h uintptr
	hr, _, _ := syscall.SyscallN(v.evt().get_CurrentNativeWindowHandle, uintptr(unsafe.Pointer(v.unk)), uintptr(unsafe.Pointer(&h)))
	if hr != 0 {
		return 0, 0, fmt.Errorf("CurrentNativeWindowHandle hr=0x%08x", hr)
	}
	return uint64(h), h, nil
}

// currentPattern 取 pattern IUnknown*(AddRef 1,调用方 release)。
// 不支持/失败统一 error(调用方按阶梯降级)。
func (v *uiaElement) currentPattern(patternId int32) (*uiaElement, error) {
	var punk *ole.IUnknown
	hr, _, _ := syscall.SyscallN(v.evt().GetCurrentPattern, uintptr(unsafe.Pointer(v.unk)), uintptr(patternId), uintptr(unsafe.Pointer(&punk)))
	if hr != 0 {
		return nil, fmt.Errorf("GetCurrentPattern(%d) hr=0x%08x", patternId, hr)
	}
	if punk == nil {
		return nil, errors.New("pattern not supported")
	}
	return &uiaElement{unk: punk}, nil
}


// setPerMonitorDpiAwareness 声明 Per-Monitor V2 DPI 感知:不声明则进程
// DPI-unaware,GetDpiForWindow 恒回 96、窗口坐标被系统虚拟化,HiDPI/
// 多屏下换算与消息坐标全部失真(审查 P1)。user32 直调,Win10 1703+。
var procSetProcessDpiAwarenessContext = user32.NewProc("SetProcessDpiAwarenessContext")

func setPerMonitorDpiAwareness() {
	const perMonitorV2 = ^uintptr(3) // DPI_AWARENESS_CONTEXT_PER_MONITOR_AWARE_V2 = ((HANDLE)-4)
	_, _, _ = procSetProcessDpiAwarenessContext.Call(perMonitorV2) // 失败(旧系统)容忍:沿用系统默认
}

// ---- uiaBackend:backend 接口的 Windows 实现 ----

type uiaBackend struct {
	uia    *uiaAutomation
	walker *uiaElement
}

// newBackend COM 初始化 + CUIAutomation + ControlViewWalker。调用线程
// 此后不得更换(serveConn 已 LockOSThread)。
func newBackend() (backend, error) {
	if err := ole.CoInitializeEx(0, ole.COINIT_APARTMENTTHREADED); err != nil {
		return nil, fmt.Errorf("CoInitializeEx: %w", err)
	}
	unk, cerr := ole.CreateInstance(clsidCUIAutomation, iidIUIAutomation)
	if cerr != nil {
		return nil, fmt.Errorf("CreateInstance(CUIAutomation): %w", cerr)
	}
	b := &uiaAutomation{unk: unk}
	var walkerRaw *ole.IUnknown
	if hr, _, _ := syscall.SyscallN(b.vt().GetControlViewWalker, uintptr(unsafe.Pointer(unk)), uintptr(unsafe.Pointer(&walkerRaw))); hr != 0 {
		unk.Release()
		return nil, fmt.Errorf("get_ControlViewWalker hr=0x%08x", hr)
	}
	walker := &uiaElement{unk: walkerRaw}
	return &uiaBackend{uia: b, walker: walker}, nil
}

// globalInputEnvEnabled 机器环境旋钮 XNC_CU_GLOBAL_INPUT=1:进程环境
// (用户环境块)或 HKLM 会话管理器环境(注册表环境——契约 #4:服务环境
// 不透传,用户态进程自取)。
func globalInputEnvEnabled() bool {
	if v, _ := syscall.Getenv("XNC_CU_GLOBAL_INPUT"); v == "1" {
		return true
	}
	k, err := registry.OpenKey(registry.LOCAL_MACHINE,
		`SYSTEM\CurrentControlSet\Control\Session Manager\Environment`, registry.QUERY_VALUE)
	if err != nil {
		return false
	}
	defer k.Close()
	v, _, err := k.GetStringValue("XNC_CU_GLOBAL_INPUT")
	return err == nil && v == "1"
}

// apps 顶层窗口浅枚举(EnumWindows:可见+有标题+非 DWM cloaked+非
// tool window;pid 非零时过滤)。元素树由 walk 按需展开。
func (b *uiaBackend) apps(pid uint32) ([]proto.CuApp, error) {
	type winInfo struct {
		hwnd  uintptr
		title string
		pid   uint32
	}
	var wins []winInfo
	cb := syscall.NewCallback(func(hwnd uintptr, _ uintptr) uintptr {
		var cloaked uint32 // DWMWA_CLOAKED=13(UWP 幽灵窗口过滤)
		dwmGetWindowAttribute(hwnd, 13, unsafe.Pointer(&cloaked), 4)
		if cloaked != 0 {
			return 1
		}
		if !isWindowVisible(hwnd) || getWindowLong(hwnd, gwlExStyle)&wsExToolwindow != 0 {
			return 1
		}
		title := windowText(hwnd)
		if title == "" {
			return 1
		}
		var wpid uint32
		getWindowThreadProcessId(hwnd, &wpid)
		if pid != 0 && wpid != pid {
			return 1
		}
		wins = append(wins, winInfo{hwnd: hwnd, title: title, pid: wpid})
		return 1
	})
	enumWindows(cb, 0)

	out := make([]proto.CuApp, 0, len(wins))
	for _, w := range wins {
		out = append(out, proto.CuApp{
			Pid: w.pid, Name: processImageName(w.pid), Title: w.title,
			Hwnd: uint64(w.hwnd), Rect: physicalToLogicalRect(windowRect(w.hwnd), w.hwnd),
		})
	}
	return out, nil
}

const maxTreeDepth = 64

// walk 自窗口元素 DFS(ControlView):预算含根,超限/超深截断(truncated
// 置位)。元素引用生命周期:注册进 ref 表的由 dispose 释放;截断/读取
// 失败的在原位释放。兄弟迭代先取 next 再消费 child(截断路径会释放
// child,先消费会 use-after-free)。
func (b *uiaBackend) walk(app proto.CuApp, remaining *int, reg refRegister) (*proto.CuElement, bool, error) {
	var rootRaw *ole.IUnknown
	if hr, _, _ := syscall.SyscallN(b.uia.vt().ElementFromHandle,
		uintptr(unsafe.Pointer(b.uia.unk)), uintptr(app.Hwnd), uintptr(unsafe.Pointer(&rootRaw))); hr != 0 {
		return nil, false, fmt.Errorf("ElementFromHandle hr=0x%08x", hr)
	}
	root := &uiaElement{unk: rootRaw}
	truncated := false

	var build func(el *uiaElement, depth int) *proto.CuElement
	build = func(el *uiaElement, depth int) *proto.CuElement {
		if *remaining <= 0 || depth > maxTreeDepth {
			el.release()
			truncated = true
			return nil
		}
		*remaining--
		node, rid, phys, ok := b.readElement(el)
		if !ok {
			// 属性读取失败 = 诚实截断(spec §1.1:不静默丢),非仅预算路径
			el.release()
			truncated = true
			return nil
		}
		regHwnd := app.Hwnd
		if _, eh, herr := el.hwnd(); herr == nil {
			regHwnd = uint64(eh) // 元素自身 hwnd(与 verify 同源;无 HWND 的纯 UIA 元素回落窗口级)
		}
		node.Ref = reg(el, rid, phys, regHwnd)
		// 子树:FirstChild + NextSibling 迭代;next 先取(见函数头)。
		var childRaw *ole.IUnknown
		if hr, _, _ := syscall.SyscallN(b.walker.pvt().Slot4,
			uintptr(unsafe.Pointer(b.walker.unk)), uintptr(unsafe.Pointer(el.unk)), uintptr(unsafe.Pointer(&childRaw))); hr == 0 && childRaw != nil {
			for childRaw != nil {
				var nextRaw *ole.IUnknown
				nhr, _, _ := syscall.SyscallN(b.walker.pvt().Slot6,
					uintptr(unsafe.Pointer(b.walker.unk)), uintptr(unsafe.Pointer(childRaw)), uintptr(unsafe.Pointer(&nextRaw)))
				child := &uiaElement{unk: childRaw}
				c := build(child, depth+1)
				if c != nil {
					node.Children = append(node.Children, c)
				}
				if nhr != 0 || nextRaw == nil {
					break
				}
				childRaw = nextRaw
			}
		}
		return &node.CuElement
	}

	rootNode := build(root, 0)
	return rootNode, truncated, nil
}

// cuNode proto 节点 + 注册所需身份缓存。
type cuNode struct {
	proto.CuElement
	rid  string
	phys [4]int
}

// readElement 属性读取;失败返回 ok=false(调用方负责 release)。
// 密码元素 value 恒 <redacted>(红线,spec §11.4)。
func (b *uiaBackend) readElement(el *uiaElement) (*cuNode, string, [4]int, bool) {
	rid, err := el.runtimeId()
	if err != nil {
		return nil, "", [4]int{}, false
	}
	phys, err := el.rect()
	if err != nil {
		return nil, "", [4]int{}, false
	}
	ct, _ := el.i32Prop(el.evt().get_CurrentControlType, "CurrentControlType")
	name, _ := el.strProp(el.evt().get_CurrentName, "CurrentName")
	enabled, _ := el.boolProp(el.evt().get_CurrentIsEnabled, "CurrentIsEnabled")
	password, _ := el.boolProp(el.evt().get_CurrentIsPassword, "CurrentIsPassword")
	_, hwndRaw, _ := el.hwnd()

	node := &cuNode{rid: rid, phys: phys}
	node.Role = controlTypeNames[ct]
	node.Name = name
	if hwndRaw != 0 {
		node.Rect = physicalToLogicalRect(phys, hwndRaw)
	} else {
		node.Rect = [4]int{} // 无 HWND 的纯 UIA 元素:坐标语义不明,置空
	}
	en := enabled
	node.Enabled = &en
	node.Password = password

	// patterns:Invoke/Value 试探(引用即取即释)。Value 顺带读现值。
	if punk, perr := el.currentPattern(uiaPatternInvoke); perr == nil {
		node.Patterns = append(node.Patterns, "invoke")
		punk.release()
	}
	if punk, perr := el.currentPattern(uiaPatternValue); perr == nil {
		node.Patterns = append(node.Patterns, "value")
		if password {
			node.Value = "<redacted>"
		} else if s, serr := valuePatternCurrent(punk); serr == nil {
			node.Value = s
		}
		punk.release()
	}
	return node, rid, phys, true
}

// valuePatternCurrent ValuePattern::get_CurrentValue(槽 4)。
func valuePatternCurrent(punk *uiaElement) (string, error) {
	var b *uint16
	if hr, _, _ := syscall.SyscallN(punk.pvt().Slot4, uintptr(unsafe.Pointer(punk.unk)), uintptr(unsafe.Pointer(&b))); hr != 0 {
		return "", fmt.Errorf("CurrentValue hr=0x%08x", hr)
	}
	if b == nil {
		return "", nil
	}
	defer sysFreeString(b)
	return bstrToString(b), nil
}

// verify 失效纪律重读(RuntimeId+物理几何+hwnd)。
func (b *uiaBackend) verify(h any) (string, [4]int, uint64, error) {
	el, ok := h.(*uiaElement)
	if !ok || el == nil {
		return "", [4]int{}, 0, errors.New("bad handle")
	}
	rid, err := el.runtimeId()
	if err != nil {
		return "", [4]int{}, 0, err
	}
	rect, err := el.rect()
	if err != nil {
		return "", [4]int{}, 0, err
	}
	id, _, err := el.hwnd()
	if err != nil {
		return "", [4]int{}, 0, err
	}
	return rid, rect, id, nil
}

// dispose Release 元素引用(快照换代)。
func (b *uiaBackend) dispose(h any) {
	if el, ok := h.(*uiaElement); ok && el != nil {
		el.release()
	}
}

// act 平台操作(spec §5.3 输入阶梯;真实 SendInput 经 globalAllowed
// 双门禁)。
func (b *uiaBackend) act(h any, cached cuRefEntry, a proto.CuAct, globalAllowed bool) proto.CuResult {
	el, ok := h.(*uiaElement)
	if !ok || el == nil {
		return proto.CuResult{Ok: false, Code: proto.CuCodeInternal, Detail: "bad handle"}
	}
	switch a.Action {
	case "click":
		return b.click(el, a, globalAllowed)
	case "type_text":
		return b.typeText(el, a, globalAllowed)
	case "press_key":
		return b.pressKey(el, a, globalAllowed)
	default:
		return proto.CuResult{Ok: false, Code: proto.CuCodeBadRequest, Detail: "unknown action"}
	}
}

func (b *uiaBackend) click(el *uiaElement, a proto.CuAct, globalAllowed bool) proto.CuResult {
	clicks := a.Clicks
	if clicks == 0 {
		clicks = 1 // 缺省单击
	}
	if clicks < 1 || clicks > 3 {
		return proto.CuResult{Ok: false, Code: proto.CuCodeBadRequest, Detail: "clicks must be 1..3"}
	}
	// 阶梯 0(显式 method=global):真实鼠标点击——自绘 UI(消息/Invoke
	// 不生效或不给键盘焦点)的唯一可靠路径;物理屏幕坐标(进程已声明
	// Per-Monitor V2 DPI 感知,rect 即物理像素)。
	if a.Method == "global" {
		if !globalAllowed {
			return proto.CuResult{Ok: false, Code: proto.CuCodeGlobalDisabled,
				Detail: "real input requires session globalInput=true AND node XNC_CU_GLOBAL_INPUT=1"}
		}
		rect, rerr := el.rect()
		if rerr != nil {
			return proto.CuResult{Ok: false, Code: proto.CuCodeInternal, Detail: rerr.Error()}
		}
		if err := sendInputMouseClick(
			(rect[0]+rect[2])/2, (rect[1]+rect[3])/2, clicks); err != nil {
			return proto.CuResult{Ok: false, Code: proto.CuCodeInternal, Detail: err.Error()}
		}
		return proto.CuResult{Ok: true, Detail: "clicked via SendInput mouse"}
	}
	// 阶梯 1:UIA Invoke(语义激活,非侵入)。Invoke 存在但失败 = 元素
	// 状态问题(禁用等),坐标绕过反而危险,不降级。
	if punk, err := el.currentPattern(uiaPatternInvoke); err == nil {
		ierr := invokePattern(punk)
		punk.release()
		if ierr == nil {
			return proto.CuResult{Ok: true}
		}
		return proto.CuResult{Ok: false, Code: proto.CuCodeInternal, Detail: "invoke: " + ierr.Error()}
	}
	// 阶梯 2:窗口消息坐标点击(现值矩形中心,物理像素)。
	_, hwnd, err := el.hwnd()
	if err != nil || hwnd == 0 {
		return proto.CuResult{Ok: false, Code: proto.CuCodePatternUnsupported,
			Detail: "no invoke pattern and no native window for message click"}
	}
	rect, rerr := el.rect()
	if rerr != nil {
		return proto.CuResult{Ok: false, Code: proto.CuCodeInternal, Detail: rerr.Error()}
	}
	// UIA rect 是屏幕坐标;WM_LBUTTON* 的 lParam 是目标窗口客户区坐标——
	// 必须经 ScreenToClient(审查 P1:整窗 HWND 应用中心点会系统性偏移
	// 标题栏+边框)。lParam 用 uint16 回环编码(负客户区坐标合法)。
	pt := struct{ X, Y int32 }{int32((rect[0] + rect[2]) / 2), int32((rect[1] + rect[3]) / 2)}
	_, _, _ = procScreenToClient.Call(hwnd, uintptr(unsafe.Pointer(&pt)))
	lp := uintptr(uint16(pt.X)) | uintptr(uint16(pt.Y))<<16
	for i := 0; i < clicks; i++ {
		postMessage(hwnd, wmLButtonDown, mkLButton, lp)
		postMessage(hwnd, wmLButtonUp, 0, lp)
	}
	return proto.CuResult{Ok: true, Detail: "clicked via window message"}
}

func (b *uiaBackend) typeText(el *uiaElement, a proto.CuAct, globalAllowed bool) proto.CuResult {
	if a.Text == "" {
		return proto.CuResult{Ok: false, Code: proto.CuCodeBadRequest, Detail: "text required"}
	}
	// 密码红线:重读现值,不信任快照缓存。
	if pw, err := el.boolProp(el.evt().get_CurrentIsPassword, "CurrentIsPassword"); err == nil && pw {
		return proto.CuResult{Ok: false, Code: proto.CuCodePasswordField,
			Detail: "password field input refused"}
	}
	// 阶梯 0(显式 method=global):真实键入 VK_PACKET——自绘 UI 的唯一
	// 可靠路径;须双门禁(会话 globalInput ∧ 机器 XNC_CU_GLOBAL_INPUT)。
	if a.Method == "global" {
		if !globalAllowed {
			return proto.CuResult{Ok: false, Code: proto.CuCodeGlobalDisabled,
				Detail: "real input requires session globalInput=true AND node XNC_CU_GLOBAL_INPUT=1"}
		}
		if hr, _, _ := syscall.SyscallN(el.evt().SetFocus, uintptr(unsafe.Pointer(el.unk))); hr != 0 {
			return proto.CuResult{Ok: false, Code: proto.CuCodeInternal, Detail: fmt.Sprintf("SetFocus hr=0x%08x", hr)}
		}
		if err := sendInputUnicode(a.Text); err != nil {
			return proto.CuResult{Ok: false, Code: proto.CuCodeInternal, Detail: err.Error()}
		}
		return proto.CuResult{Ok: true, Detail: "typed via SendInput VK_PACKET"}
	}
	// 阶梯 1:Value Pattern SetValue。
	if punk, err := el.currentPattern(uiaPatternValue); err == nil {
		serr := valuePatternSetValue(punk, a.Text)
		punk.release()
		if serr == nil {
			return proto.CuResult{Ok: true}
		}
		return proto.CuResult{Ok: false, Code: proto.CuCodeInternal, Detail: "set_value: " + serr.Error()}
	}
	// 阶梯 2:WM_SETTEXT(替换全文,文档化语义)。
	_, hwnd, err := el.hwnd()
	if err != nil || hwnd == 0 {
		return proto.CuResult{Ok: false, Code: proto.CuCodeNoFocus,
			Detail: "no value pattern and no native window for WM_SETTEXT"}
	}
	p, uerr := windows.UTF16PtrFromString(a.Text)
	if uerr != nil {
		return proto.CuResult{Ok: false, Code: proto.CuCodeBadRequest, Detail: "text not utf16-encodable"}
	}
	// SendMessageTimeout:同步发送(跨进程 WM_SETTEXT 由系统封送字符串
	// 指针),2s 超时防目标窗口挂起;结果弃用(尽力投递语义)。
	const smtoNormal = 0
	_, _, _ = procSendMessageTimeoutW.Call(hwnd, uintptr(wmSetText), 0,
		uintptr(unsafe.Pointer(p)), uintptr(smtoNormal), 2000)
	return proto.CuResult{Ok: true, Detail: "set via WM_SETTEXT (full replace)"}
}

// sendInputUnicode KEYEVENTF_UNICODE(VK_PACKET)逐码点真实键入——任意
// 应用可用(含无障碍面缺失的自绘 UI)且支持非 ASCII(中文);前置:目标已
// 聚焦(调用方先 SetFocus/click)。\r\n 作为回车键事件发送。
func sendInputUnicode(text string) error {
	runes := []rune(text)
	for i, r := range runes {
		if r == '\r' {
			continue // CRLF 的 CR 丢弃,由 LF 走回车
		}
		if r == '\n' {
			if err := sendKey(0x0D, true); err != nil {
				return err
			}
			if err := sendKey(0x0D, false); err != nil {
				return err
			}
			continue
		}
		if err := sendUnicodeRune(uint16(r)); err != nil {
			return fmt.Errorf("rune %d (#%d): %w", r, i, err)
		}
	}
	return nil
}

// sendInputMouseClick 真实鼠标:绝对移动(0..65535 归一化虚拟屏坐标,
// 支持负坐标主屏左侧)→ 左键 N 次。移动后小睡让窗口完成焦点切换。
func sendInputMouseClick(x, y, clicks int) error {
	const (
		mouseeventfMove      = 0x0001
		mouseeventfLeftDown  = 0x0002
		mouseeventfLeftUp    = 0x0004
		mouseeventfAbsolute  = 0x8000
	)
	vx := int(int32Call(procGetSystemMetrics, 76)) // SM_XVIRTUALSCREEN
	vy := int(int32Call(procGetSystemMetrics, 77)) // SM_YVIRTUALSCREEN
	cx := int(int32Call(procGetSystemMetrics, 78)) // SM_CXVIRTUALSCREEN
	cy := int(int32Call(procGetSystemMetrics, 79)) // SM_CYVIRTUALSCREEN
	if cx <= 0 || cy <= 0 {
		return errors.New("virtual screen metrics unavailable")
	}
	nx := (x-vx)*65535/(cx-1)
	ny := (y-vy)*65535/(cy-1)
	if nx < 0 { nx = 0 }
	if ny < 0 { ny = 0 }
	if nx > 65535 { nx = 65535 }
	if ny > 65535 { ny = 65535 }
	move := tagMouseInput{Type: 0, Mi: mouseInput{Dx: int32(nx), Dy: int32(ny), DwFlags: mouseeventfMove | mouseeventfAbsolute}}
	if err := sendOneMouse(move); err != nil {
		return err
	}
	time.Sleep(120 * time.Millisecond)
	for i := 0; i < clicks; i++ {
		if err := sendOneMouse(tagMouseInput{Type: 0, Mi: mouseInput{DwFlags: mouseeventfLeftDown}}); err != nil {
			return err
		}
		time.Sleep(40 * time.Millisecond)
		if err := sendOneMouse(tagMouseInput{Type: 0, Mi: mouseInput{DwFlags: mouseeventfLeftUp}}); err != nil {
			return err
		}
		if i < clicks-1 {
			time.Sleep(80 * time.Millisecond)
		}
	}
	return nil
}

// mouseInput/MOUSEINPUT:dx,dy(绝对归一化坐标),flags;尾部时间/额外
// 信息字段对点击无意义但结构尺寸必须对齐(MOUSEINPUT 28B,union 按
// 最大成员 MOUSEINPUT 计,INPUT 总 40B 对齐)。
type mouseInput struct {
	Dx, Dy         int32
	MouseData      uint32
	DwFlags        uint32
	Time           uint32
	DwExtraInfo    uintptr
}

type tagMouseInput struct {
	Type uint32
	_    [4]byte // INPUT 联合体 8 字节对齐垫层
	Mi   mouseInput
}

func int32Call(p *syscall.LazyProc, index int) int32 {
	r, _, _ := p.Call(uintptr(index))
	return int32(r)
}

var procGetSystemMetrics = user32.NewProc("GetSystemMetrics")

func sendOneMouse(in tagMouseInput) error {
	if n, _, err := procSendInput.Call(1, uintptr(unsafe.Pointer(&in)), unsafe.Sizeof(in)); n == 0 {
		return fmt.Errorf("SendInput blocked: %v", err)
	}
	return nil
}

// sendUnicodeRune VK_PACKET down/up(SendInput,KEYEVENTF_UNICODE)。
func sendUnicodeRune(u uint16) error {
	const keyeventfUnicode = 0x0004
	for _, down := range []bool{true, false} {
		flags := uint32(keyeventfUnicode)
		if !down {
			flags |= keyeventfKeyup
		}
		in := tagInput{Type: 1 /*INPUT_KEYBOARD*/, Ki: keyboardInput{
			WVk: 0, WScan: u, DwFlags: flags,
		}}
		if n, _, err := procSendInput.Call(1, uintptr(unsafe.Pointer(&in)), unsafe.Sizeof(in)); n == 0 {
			return fmt.Errorf("SendInput blocked: %v", err)
		}
	}
	return nil
}

func (b *uiaBackend) pressKey(el *uiaElement, a proto.CuAct, globalAllowed bool) proto.CuResult {
	if a.Key == "" {
		return proto.CuResult{Ok: false, Code: proto.CuCodeBadRequest, Detail: "key required"}
	}
	keys := parseKeyCombo(a.Key)
	if len(keys) == 0 {
		return proto.CuResult{Ok: false, Code: proto.CuCodeBadRequest, Detail: "unrecognized key: " + a.Key}
	}
	// 组合键经窗口消息不改变键盘状态(ctrl+a 退化为 a)——拒绝,要求
	// method:"global"(spec §5.3)。
	if strings.Contains(a.Key, "+") && a.Method != "global" {
		return proto.CuResult{Ok: false, Code: proto.CuCodeBadRequest,
			Detail: `combos degrade over window messages; use method:"global"`}
	}
	if a.Method == "global" {
		if !globalAllowed {
			return proto.CuResult{Ok: false, Code: proto.CuCodeGlobalDisabled,
				Detail: "real input requires session globalInput=true AND node XNC_CU_GLOBAL_INPUT=1"}
		}
		if err := sendInputCombo(keys); err != nil {
			return proto.CuResult{Ok: false, Code: proto.CuCodeInternal, Detail: err.Error()}
		}
		return proto.CuResult{Ok: true, Detail: "sent via SendInput"}
	}
	// 单键窗口消息路径(元素 HWND;GetGUIThreadInfo 焦点细化 Phase 2)。
	_, hwnd, err := el.hwnd()
	if err != nil || hwnd == 0 {
		return proto.CuResult{Ok: false, Code: proto.CuCodeNoFocus,
			Detail: "element has no native window for key messages"}
	}
	for _, vk := range keys {
		postMessage(hwnd, wmKeyDown, uintptr(vk), keyLParam(vk, false))
		if vk >= 0x20 && vk <= 0x7e { // 可打印 ASCII 补 WM_CHAR
			postMessage(hwnd, wmChar, uintptr(vk), keyLParam(vk, false))
		}
		postMessage(hwnd, wmKeyUp, uintptr(vk), keyLParam(vk, true))
	}
	return proto.CuResult{Ok: true, Detail: "sent via window messages"}
}

// invokePattern InvokePattern::Invoke(槽 3)。
func invokePattern(punk *uiaElement) error {
	if hr, _, _ := syscall.SyscallN(punk.pvt().Slot3, uintptr(unsafe.Pointer(punk.unk))); hr != 0 {
		return fmt.Errorf("Invoke hr=0x%08x", hr)
	}
	return nil
}

// valuePatternSetValue ValuePattern::SetValue(槽 3,BSTR)。
func valuePatternSetValue(punk *uiaElement, s string) error {
	b := sysAllocString(s)
	if b == nil {
		return errors.New("SysAllocString failed")
	}
	defer sysFreeString(b)
	if hr, _, _ := syscall.SyscallN(punk.pvt().Slot3, uintptr(unsafe.Pointer(punk.unk)), uintptr(unsafe.Pointer(b))); hr != 0 {
		return fmt.Errorf("SetValue hr=0x%08x", hr)
	}
	return nil
}

// ---- BSTR / SAFEARRAY(oleaut32 直调,不依赖 go-ole 细节 API) ----

var (
	oleaut32               = syscall.NewLazyDLL("oleaut32.dll")
	procSysFreeString      = oleaut32.NewProc("SysFreeString")
	procSafeArrayGetLBound = oleaut32.NewProc("SafeArrayGetLBound")
	procSafeArrayGetUBound = oleaut32.NewProc("SafeArrayGetUBound")
	procSafeArrayGetElement = oleaut32.NewProc("SafeArrayGetElement")
	procSafeArrayDestroy   = oleaut32.NewProc("SafeArrayDestroy")
)

func sysAllocString(s string) *uint16 {
	// 委托 go-ole 的 SysAllocString(其模块内的 uintptr 回转不进本包
	// 的 vet 扫描;本地同款转换会被 unsafeptr 检查拦下)。
	b := ole.SysAllocString(s)
	if b == nil {
		return nil
	}
	return (*uint16)(unsafe.Pointer(b))
}

func sysFreeString(b *uint16) {
	if b != nil {
		_, _, _ = procSysFreeString.Call(uintptr(unsafe.Pointer(b)))
	}
}

// bstrToString BSTR = 长度前缀 + UTF-16 + NUL;按 NUL 终止读取
// (SysAllocString 家族分配的 BSTR 恒有终止符)。上限 32768 字符防御
// 损坏 BSTR。
func bstrToString(b *uint16) string {
	if b == nil {
		return ""
	}
	n := 0
	for n < 32768 && *(*uint16)(unsafe.Add(unsafe.Pointer(b), uintptr(n)*2)) != 0 {
		n++
	}
	return windows.UTF16ToString(unsafe.Slice(b, n))
}

// safeArrayIntString VT_I4 SAFEARRAY → "a/b/c" 稳定串;读毕销毁数组
// (GetRuntimeId 的数组归调用方所有)。
func safeArrayIntString(sa unsafe.Pointer) (string, error) {
	if sa == nil {
		return "", errors.New("nil safearray")
	}
	defer procSafeArrayDestroy.Call(uintptr(sa)) //nolint:errcheck
	var lb, ub int32
	if r, _, _ := procSafeArrayGetLBound.Call(uintptr(sa), 1, uintptr(unsafe.Pointer(&lb))); r != 0 {
		return "", fmt.Errorf("SafeArrayGetLBound hr=0x%x", r)
	}
	if r, _, _ := procSafeArrayGetUBound.Call(uintptr(sa), 1, uintptr(unsafe.Pointer(&ub))); r != 0 {
		return "", fmt.Errorf("SafeArrayGetUBound hr=0x%x", r)
	}
	parts := make([]string, 0, ub-lb+1)
	for i := lb; i <= ub; i++ {
		var n int32
		if r, _, _ := procSafeArrayGetElement.Call(uintptr(sa),
			uintptr(unsafe.Pointer(&i)), uintptr(unsafe.Pointer(&n))); r != 0 {
			return "", fmt.Errorf("SafeArrayGetElement hr=0x%x", r)
		}
		parts = append(parts, strconv.Itoa(int(n)))
	}
	return strings.Join(parts, "/"), nil
}

// ---- Win32 直调(枚举/DPI/消息/SendInput) ----

var (
	user32                       = syscall.NewLazyDLL("user32.dll")
	procEnumWindows              = user32.NewProc("EnumWindows")
	procIsWindowVisible          = user32.NewProc("IsWindowVisible")
	procGetWindowTextW           = user32.NewProc("GetWindowTextW")
	procGetWindowTextLengthW     = user32.NewProc("GetWindowTextLengthW")
	procGetWindowThreadProcessId = user32.NewProc("GetWindowThreadProcessId")
	procGetWindowLongW           = user32.NewProc("GetWindowLongW")
	procGetWindowRect            = user32.NewProc("GetWindowRect")
	procDwmGetWindowAttribute    = syscall.NewLazyDLL("dwmapi.dll").NewProc("DwmGetWindowAttribute")
	procGetDpiForWindow          = user32.NewProc("GetDpiForWindow")
	procMapVirtualKeyW           = user32.NewProc("MapVirtualKeyW")
	procPostMessageW             = user32.NewProc("PostMessageW")
	procScreenToClient           = user32.NewProc("ScreenToClient")
	procSendMessageTimeoutW      = user32.NewProc("SendMessageTimeoutW")
)

const (
	gwlExStyle     = -20
	wsExToolwindow = 0x00000080
	wmKeyDown      = 0x0100
	wmKeyUp        = 0x0101
	wmChar         = 0x0102
	wmSetText      = 0x000C
	wmLButtonDown  = 0x0201
	wmLButtonUp    = 0x0202
	mkLButton      = 0x0001
	mapvkVkToVsc   = 0
)

func enumWindows(cb uintptr, lparam uintptr) bool {
	r, _, _ := procEnumWindows.Call(cb, lparam)
	return r != 0
}

func isWindowVisible(hwnd uintptr) bool {
	r, _, _ := procIsWindowVisible.Call(hwnd)
	return r != 0
}

func dwmGetWindowAttribute(hwnd uintptr, attr uint32, out unsafe.Pointer, size uint32) {
	_, _, _ = procDwmGetWindowAttribute.Call(hwnd, uintptr(attr), uintptr(out), uintptr(size))
}

func windowText(hwnd uintptr) string {
	n, _, _ := procGetWindowTextLengthW.Call(hwnd)
	if n == 0 {
		return ""
	}
	buf := make([]uint16, n+1)
	procGetWindowTextW.Call(hwnd, uintptr(unsafe.Pointer(&buf[0])), n+1)
	return strings.TrimRight(windows.UTF16ToString(buf), "\x00")
}

func getWindowThreadProcessId(hwnd uintptr, pid *uint32) {
	_, _, _ = procGetWindowThreadProcessId.Call(hwnd, uintptr(unsafe.Pointer(pid)))
}

func getWindowLong(hwnd uintptr, index int32) int32 {
	r, _, _ := procGetWindowLongW.Call(hwnd, uintptr(index))
	return int32(r)
}

func windowRect(hwnd uintptr) [4]int {
	var r struct{ L, T, R, B int32 }
	_, _, _ = procGetWindowRect.Call(hwnd, uintptr(unsafe.Pointer(&r)))
	return [4]int{int(r.L), int(r.T), int(r.R), int(r.B)}
}

// physicalToLogicalRect 按元素所属窗口 DPI 换算(spec §6.3 DPI 桥);
// 无 HWND(纯 UIA 元素)退 primary DPI 由调用方处理。
func physicalToLogicalRect(phys [4]int, hwnd uintptr) [4]int {
	dpi := 96
	if hwnd != 0 {
		if d, _, _ := procGetDpiForWindow.Call(hwnd); d != 0 && d >= 96 {
			dpi = int(d)
		}
	}
	if dpi == 96 {
		return phys
	}
	return [4]int{phys[0] * 96 / dpi, phys[1] * 96 / dpi, phys[2] * 96 / dpi, phys[3] * 96 / dpi}
}

func postMessage(hwnd uintptr, msg uint32, wp, lp uintptr) {
	_, _, _ = procPostMessageW.Call(hwnd, uintptr(msg), wp, lp)
}

// keyLParam 键消息 lParam:repeat=1 + 扫描码<<16(释放位/前态按需)。
func keyLParam(vk uint16, up bool) uintptr {
	sc, _, _ := procMapVirtualKeyW.Call(uintptr(vk), mapvkVkToVsc)
	lp := uintptr(1) | sc<<16
	if up {
		lp |= 1<<30 | 1<<31
	}
	return lp
}

func processImageName(pid uint32) string {
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return ""
	}
	defer windows.CloseHandle(h)
	var buf [windows.MAX_PATH]uint16
	size := uint32(len(buf))
	if err := windows.QueryFullProcessImageName(h, 0, &buf[0], &size); err != nil {
		return ""
	}
	s := windows.UTF16ToString(buf[:size])
	if i := strings.LastIndexByte(s, '\\'); i >= 0 {
		return s[i+1:]
	}
	return s
}

// ---- 键名解析 + SendInput(真实输入,双门禁后) ----

var keyNameToVK = map[string]uint16{
	"enter": 0x0D, "return": 0x0D, "esc": 0x1B, "escape": 0x1B,
	"tab": 0x09, "backspace": 0x08, "delete": 0x2E, "del": 0x2E,
	"space": 0x20, "up": 0x26, "down": 0x28, "left": 0x25, "right": 0x27,
	"home": 0x24, "end": 0x23, "pageup": 0x21, "pgup": 0x21,
	"pagedown": 0x22, "pgdn": 0x22, "insert": 0x2D, "ins": 0x2D,
	"ctrl": 0x11, "alt": 0x12, "shift": 0x10, "win": 0x5B, "apps": 0x5D,
	"f1": 0x70, "f2": 0x71, "f3": 0x72, "f4": 0x73, "f5": 0x74, "f6": 0x75,
	"f7": 0x76, "f8": 0x77, "f9": 0x78, "f10": 0x79, "f11": 0x7A, "f12": 0x7B,
}

// parseKeyCombo "ctrl+a" → [VK_CONTROL,'A'];单字符 → 大写 ASCII VK。
func parseKeyCombo(s string) []uint16 {
	var out []uint16
	for _, part := range strings.Split(strings.ToLower(s), "+") {
		part = strings.TrimSpace(part)
		if part == "" {
			return nil
		}
		if vk, ok := keyNameToVK[part]; ok {
			out = append(out, vk)
			continue
		}
		if len(part) == 1 {
			c := part[0]
			if c >= 0x20 && c <= 0x7e {
				out = append(out, uint16(strings.ToUpper(part)[0]))
				continue
			}
		}
		return nil
	}
	return out
}

// sendInputCombo 真实键击:修饰键按下 → 主键 down/up → 修饰键逆序释放;
// 任一步失败尽力释放已按下键(OCU windows-input.md discipline)。
func sendInputCombo(keys []uint16) error {
	if len(keys) == 0 {
		return errors.New("empty combo")
	}
	var pressed []uint16
	release := func() {
		for i := len(pressed) - 1; i >= 0; i-- {
			_ = sendKey(pressed[i], false)
		}
	}
	main := keys[len(keys)-1]
	for _, m := range keys[:len(keys)-1] {
		if err := sendKey(m, true); err != nil {
			release()
			return err
		}
		pressed = append(pressed, m)
	}
	if err := sendKey(main, true); err != nil {
		release()
		return err
	}
	if err := sendKey(main, false); err != nil {
		release()
		return err
	}
	release()
	return nil
}

// ---- SendInput(x/sys/windows 未导出;user32 直调,INPUT 键盘形态) ----

// keyeventfKeyup SendInput 键事件释放位(winuser.h KEYEVENTF_KEYUP)。
const keyeventfKeyup = 0x0002

type keyboardInput struct {
	WVk         uint16
	WScan       uint16
	DwFlags     uint32
	Time        uint32
	DwExtraInfo uintptr
}

type tagInput struct {
	Type uint32
	Ki   keyboardInput
	// MOUSEDINPUT/HARDWAREINPUT 与 KEYBDINPUT 等长(24B 对齐后),键
	// 盘形态下共用槽位即可;union 总大小按 KEYBDINPUT+Type 对齐。
	_ [8]byte
}

var procSendInput = user32.NewProc("SendInput")

func sendKey(vk uint16, down bool) error {
	flags := uint32(0)
	if !down {
		flags = keyeventfKeyup
	}
	in := tagInput{Type: 1 /* INPUT_KEYBOARD */, Ki: keyboardInput{WVk: vk, DwFlags: flags}}
	n, _, err := procSendInput.Call(1, uintptr(unsafe.Pointer(&in)), unsafe.Sizeof(in))
	if n == 0 {
		return fmt.Errorf("SendInput blocked: %v", err)
	}
	return nil
}
