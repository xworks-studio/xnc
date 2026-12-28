//go:build windows

// uia_windows.go — Windows UIA COM 后端(拆分后保留后端实现与输入阶梯;
// COM 虚表见 com_windows.go,Win32 见 win32_windows.go,SendInput 见
// input_windows.go)。
//
// 线程模型:全部调用来自 run()/serveConn 的 LockOSThread 线程(STA)。
package main

import (
	"errors"
	"fmt"
	"strings"
	"syscall"
	"unsafe"

	"github.com/go-ole/go-ole"
	"golang.org/x/sys/windows"

	"xnc/proto"
)

type uiaBackend struct {
	uia    *uiaAutomation
	walker *uiaElement
	comOK  bool
}

// newBackend COM 初始化 + CUIAutomation + ControlViewWalker。调用线程
// 此后不得更换(run 已 LockOSThread)。错误路径均释放资源并 CoUninitialize。
func newBackend() (backend, error) {
	if err := ole.CoInitializeEx(0, ole.COINIT_APARTMENTTHREADED); err != nil {
		return nil, fmt.Errorf("CoInitializeEx: %w", err)
	}
	unk, cerr := ole.CreateInstance(clsidCUIAutomation, iidIUIAutomation)
	if cerr != nil {
		ole.CoUninitialize()
		return nil, fmt.Errorf("CreateInstance(CUIAutomation): %w", cerr)
	}
	b := &uiaAutomation{unk: unk}
	var walkerRaw *ole.IUnknown
	if hr, _, _ := syscall.SyscallN(b.vt().GetControlViewWalker, uintptr(unsafe.Pointer(unk)), uintptr(unsafe.Pointer(&walkerRaw))); hr != 0 {
		unk.Release()
		ole.CoUninitialize()
		return nil, fmt.Errorf("get_ControlViewWalker hr=0x%08x", hr)
	}
	walker := &uiaElement{unk: walkerRaw}
	return &uiaBackend{uia: b, walker: walker, comOK: true}, nil
}

// close 释放 COM 根对象并反初始化当前 STA 线程。
func (b *uiaBackend) close() {
	if b.walker != nil {
		b.walker.release()
		b.walker = nil
	}
	if b.uia != nil {
		b.uia.unk.Release()
		b.uia = nil
	}
	if b.comOK {
		ole.CoUninitialize()
		b.comOK = false
	}
}

// apps 顶层窗口浅枚举(可见+有标题+非 DWM cloaked+非 tool window)。
func (b *uiaBackend) apps(pid uint32) ([]proto.CuApp, error) {
	wins := enumTopWindows(pid)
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
// 置位)。兄弟迭代先取 next 再消费 child;额度耗尽立刻释放 nextRaw 并中止。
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
			el.release()
			truncated = true
			return nil
		}
		regHwnd := app.Hwnd
		if _, eh, herr := el.hwnd(); herr == nil {
			regHwnd = uint64(eh)
		}
		node.Ref = reg(el, rid, phys, regHwnd)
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
				if *remaining <= 0 {
					(&uiaElement{unk: nextRaw}).release()
					truncated = true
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

type cuNode struct {
	proto.CuElement
	rid  string
	phys [4]int
}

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
		node.Rect = [4]int{}
	}
	en := enabled
	node.Enabled = &en
	node.Password = password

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

func (b *uiaBackend) dispose(h any) {
	if el, ok := h.(*uiaElement); ok && el != nil {
		el.release()
	}
}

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
		clicks = 1
	}
	if clicks < 1 || clicks > 3 {
		return proto.CuResult{Ok: false, Code: proto.CuCodeBadRequest, Detail: "clicks must be 1..3"}
	}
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
	if punk, err := el.currentPattern(uiaPatternInvoke); err == nil {
		ierr := invokePattern(punk)
		punk.release()
		if ierr == nil {
			return proto.CuResult{Ok: true}
		}
		return proto.CuResult{Ok: false, Code: proto.CuCodeInternal, Detail: "invoke: " + ierr.Error()}
	}
	_, hwnd, err := el.hwnd()
	if err != nil || hwnd == 0 {
		return proto.CuResult{Ok: false, Code: proto.CuCodePatternUnsupported,
			Detail: "no invoke pattern and no native window for message click"}
	}
	rect, rerr := el.rect()
	if rerr != nil {
		return proto.CuResult{Ok: false, Code: proto.CuCodeInternal, Detail: rerr.Error()}
	}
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
	if pw, err := el.boolProp(el.evt().get_CurrentIsPassword, "CurrentIsPassword"); err == nil && pw {
		return proto.CuResult{Ok: false, Code: proto.CuCodePasswordField,
			Detail: "password field input refused"}
	}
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
	if punk, err := el.currentPattern(uiaPatternValue); err == nil {
		serr := valuePatternSetValue(punk, a.Text)
		punk.release()
		if serr == nil {
			return proto.CuResult{Ok: true}
		}
		return proto.CuResult{Ok: false, Code: proto.CuCodeInternal, Detail: "set_value: " + serr.Error()}
	}
	_, hwnd, err := el.hwnd()
	if err != nil || hwnd == 0 {
		return proto.CuResult{Ok: false, Code: proto.CuCodeNoFocus,
			Detail: "no value pattern and no native window for WM_SETTEXT"}
	}
	p, uerr := windows.UTF16PtrFromString(a.Text)
	if uerr != nil {
		return proto.CuResult{Ok: false, Code: proto.CuCodeBadRequest, Detail: "text not utf16-encodable"}
	}
	const smtoNormal = 0
	_, _, _ = procSendMessageTimeoutW.Call(hwnd, uintptr(wmSetText), 0,
		uintptr(unsafe.Pointer(p)), uintptr(smtoNormal), 2000)
	return proto.CuResult{Ok: true, Detail: "set via WM_SETTEXT (full replace)"}
}

func (b *uiaBackend) pressKey(el *uiaElement, a proto.CuAct, globalAllowed bool) proto.CuResult {
	if a.Key == "" {
		return proto.CuResult{Ok: false, Code: proto.CuCodeBadRequest, Detail: "key required"}
	}
	keys := parseKeyCombo(a.Key)
	if len(keys) == 0 {
		return proto.CuResult{Ok: false, Code: proto.CuCodeBadRequest, Detail: "unrecognized key: " + a.Key}
	}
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
	_, hwnd, err := el.hwnd()
	if err != nil || hwnd == 0 {
		return proto.CuResult{Ok: false, Code: proto.CuCodeNoFocus,
			Detail: "element has no native window for key messages"}
	}
	for _, vk := range keys {
		postMessage(hwnd, wmKeyDown, uintptr(vk), keyLParam(vk, false))
		if vk >= 0x20 && vk <= 0x7e {
			postMessage(hwnd, wmChar, uintptr(vk), keyLParam(vk, false))
		}
		postMessage(hwnd, wmKeyUp, uintptr(vk), keyLParam(vk, true))
	}
	return proto.CuResult{Ok: true, Detail: "sent via window messages"}
}
