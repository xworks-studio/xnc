//go:build windows

// win32_windows.go — Win32 窗口枚举、DPI 感知、消息与进程信息直调。
//
// EnumWindows 回调提升至包级单例 syscall.NewCallback,配合 STA 单线程
// 上的 enumState 复用,彻底规避每次快照分配回调槽位导致的 ~2000 次上限崩溃
// 及 checkptr 对 lParam Go 指针转换的告警。
package main

import (
	"strings"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

var (
	user32                            = syscall.NewLazyDLL("user32.dll")
	procEnumWindows                   = user32.NewProc("EnumWindows")
	procIsWindowVisible               = user32.NewProc("IsWindowVisible")
	procGetWindowTextW                = user32.NewProc("GetWindowTextW")
	procGetWindowTextLengthW          = user32.NewProc("GetWindowTextLengthW")
	procGetWindowThreadProcessId      = user32.NewProc("GetWindowThreadProcessId")
	procGetWindowLongW                = user32.NewProc("GetWindowLongW")
	procGetWindowRect                 = user32.NewProc("GetWindowRect")
	procDwmGetWindowAttribute         = syscall.NewLazyDLL("dwmapi.dll").NewProc("DwmGetWindowAttribute")
	procGetDpiForWindow               = user32.NewProc("GetDpiForWindow")
	procMapVirtualKeyW                = user32.NewProc("MapVirtualKeyW")
	procPostMessageW                  = user32.NewProc("PostMessageW")
	procScreenToClient                = user32.NewProc("ScreenToClient")
	procSendMessageTimeoutW           = user32.NewProc("SendMessageTimeoutW")
	procSetProcessDpiAwarenessContext = user32.NewProc("SetProcessDpiAwarenessContext")
	procGetSystemMetrics              = user32.NewProc("GetSystemMetrics")
	procSendInput                     = user32.NewProc("SendInput")
	procVkKeyScanW                    = user32.NewProc("VkKeyScanW")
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

type enumWinInfo struct {
	hwnd  uintptr
	title string
	pid   uint32
}

// enumState 由 STA 服务线程独占访问,避免跨 lParam 传递 Go 指针。
var enumState struct {
	pid  uint32
	wins []enumWinInfo
}

var enumWindowsCB = syscall.NewCallback(func(hwnd uintptr, _ uintptr) uintptr {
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
	if enumState.pid != 0 && wpid != enumState.pid {
		return 1
	}
	enumState.wins = append(enumState.wins, enumWinInfo{hwnd: hwnd, title: title, pid: wpid})
	return 1
})

func enumTopWindows(pid uint32) []enumWinInfo {
	enumState.pid = pid
	enumState.wins = enumState.wins[:0]
	_, _, _ = procEnumWindows.Call(enumWindowsCB, 0)
	out := make([]enumWinInfo, len(enumState.wins))
	copy(out, enumState.wins)
	enumState.wins = nil
	return out
}

// setPerMonitorDpiAwareness 声明 Per-Monitor V2 DPI 感知(Win10 1703+)。
func setPerMonitorDpiAwareness() {
	const perMonitorV2 = ^uintptr(3) // DPI_AWARENESS_CONTEXT_PER_MONITOR_AWARE_V2 = ((HANDLE)-4)
	_, _, _ = procSetProcessDpiAwarenessContext.Call(perMonitorV2)
}

// globalInputEnvEnabled 机器环境旋钮 XNC_CU_GLOBAL_INPUT=1:进程环境
// 或 HKLM 会话管理器环境(契约 #4:服务环境不透传,用户态进程自取)。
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
	_, _, _ = procGetWindowTextW.Call(hwnd, uintptr(unsafe.Pointer(&buf[0])), n+1)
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

// physicalToLogicalRect 按元素所属窗口 DPI 换算(spec §6.3 DPI 桥)。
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

func int32Call(p *syscall.LazyProc, index int) int32 {
	r, _, _ := p.Call(uintptr(index))
	return int32(r)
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
