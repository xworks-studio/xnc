//go:build windows

// com_windows.go — UIA COM 虚表声明、元素包装及 BSTR/SAFEARRAY 辅助。
package main

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"syscall"
	"unsafe"

	"github.com/go-ole/go-ole"
	"golang.org/x/sys/windows"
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

type uiaElement struct{ unk *ole.IUnknown }

type uiaAutomationVtbl struct {
	QI, AddRef, Release                                     uintptr // 0-2
	CompareElements, CompareRuntimeIds                      uintptr // 3-4
	GetRootElement, ElementFromHandle                       uintptr // 5-6
	ElementFromPoint, GetFocusedElement                     uintptr // 7-8
	GetRootElementBuildCache, ElementFromHandleBuildCache   uintptr // 9-10
	ElementFromPointBuildCache, GetFocusedElementBuildCache uintptr // 11-12
	CreateTreeWalker, GetControlViewWalker                  uintptr // 13-14
	_                                                       [26]uintptr // 15-40(未用)
}

type elementVtbl struct {
	QI, AddRef, Release                                       uintptr // 0-2
	SetFocus                                                  uintptr // 3
	GetRuntimeId                                              uintptr // 4
	FindFirst, FindAll                                        uintptr // 5-6
	FindFirstBuildCache, FindAllBuildCache                    uintptr // 7-8
	BuildUpdatedCache                                         uintptr // 9
	GetCurrentPropertyValue, GetCurrentPropertyValueEx        uintptr // 10-11
	GetCachedPropertyValue, GetCachedPropertyValueEx          uintptr // 12-13
	GetCurrentPatternAs, GetCachedPatternAs                   uintptr // 14-15
	GetCurrentPattern, GetCachedPattern                       uintptr // 16-17
	GetCachedParent, GetCachedChildren                        uintptr // 18-19
	get_CurrentProcessId                                      uintptr // 20
	get_CurrentControlType                                    uintptr // 21
	get_CurrentLocalizedControlType                           uintptr // 22
	get_CurrentName                                           uintptr // 23
	get_CurrentAcceleratorKey, get_CurrentAccessKey           uintptr // 24-25
	get_CurrentHasKeyboardFocus, get_CurrentIsKeyboardFocusable uintptr // 26-27
	get_CurrentIsEnabled                                      uintptr // 28
	get_CurrentAutomationId                                   uintptr // 29
	get_CurrentClassName                                      uintptr // 30
	get_CurrentHelpText, get_CurrentCulture                   uintptr // 31-32
	get_CurrentIsControlElement, get_CurrentIsContentElement  uintptr // 33-34
	get_CurrentIsPassword                                     uintptr // 35
	get_CurrentNativeWindowHandle                             uintptr // 36
	get_CurrentItemType, get_CurrentIsOffscreen               uintptr // 37-38
	get_CurrentOrientation, get_CurrentFrameworkId            uintptr // 39-40
	get_CurrentIsRequiredForForm, get_CurrentItemStatus       uintptr // 41-42
	get_CurrentBoundingRectangle                              uintptr // 43
}

// walkerVtbl 亦用作 pattern 虚表解释(Invoke/SetValue 都在槽 3,
// CurrentValue 在槽 4——最小解释,避免再造三个单方法结构)。
type walkerVtbl struct {
	QI, AddRef, Release uintptr // 0-2
	Slot3               uintptr // 3(walker=GetParentElement / Invoke=Invoke / Value=SetValue)
	Slot4               uintptr // 4(walker=GetFirstChildElement / Value=CurrentValue)
	Slot5, Slot6        uintptr // 5/6(walker=GetLastChild/GetNextSibling)
}

func (v *uiaAutomation) vt() *uiaAutomationVtbl {
	return (*uiaAutomationVtbl)(unsafe.Pointer(v.unk.RawVTable))
}
func (v *uiaElement) evt() *elementVtbl { return (*elementVtbl)(unsafe.Pointer(v.unk.RawVTable)) }
func (v *uiaElement) pvt() *walkerVtbl  { return (*walkerVtbl)(unsafe.Pointer(v.unk.RawVTable)) }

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
	oleaut32                = syscall.NewLazyDLL("oleaut32.dll")
	procSysFreeString       = oleaut32.NewProc("SysFreeString")
	procSafeArrayGetLBound  = oleaut32.NewProc("SafeArrayGetLBound")
	procSafeArrayGetUBound  = oleaut32.NewProc("SafeArrayGetUBound")
	procSafeArrayGetElement = oleaut32.NewProc("SafeArrayGetElement")
	procSafeArrayDestroy    = oleaut32.NewProc("SafeArrayDestroy")
)

func sysAllocString(s string) *uint16 {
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

// bstrToString BSTR = 长度前缀 + UTF-16 + NUL;上限 32768 字符防御损坏 BSTR。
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

// safeArrayIntString VT_I4 SAFEARRAY → "a/b/c" 稳定串;读毕销毁数组。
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
