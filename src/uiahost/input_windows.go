//go:build windows

// input_windows.go — SendInput 真实输入(双门禁后)与键名解析。
package main

import (
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf16"
	"unsafe"
)

const keyeventfKeyup = 0x0002

type mouseInput struct {
	Dx, Dy      int32
	MouseData   uint32
	DwFlags     uint32
	Time        uint32
	DwExtraInfo uintptr
}

// tagMouseInput 总尺寸 40B(amd64 对齐:4 + 4 pad + 32)。
type tagMouseInput struct {
	Type uint32
	_    [4]byte
	Mi   mouseInput
}

type keyboardInput struct {
	WVk         uint16
	WScan       uint16
	DwFlags     uint32
	Time        uint32
	DwExtraInfo uintptr
}

// tagInput 总尺寸 40B(与 tagMouseInput 对齐)。
type tagInput struct {
	Type uint32
	Ki   keyboardInput
	_    [8]byte
}

// sendInputUnicode KEYEVENTF_UNICODE(VK_PACKET)逐码点真实键入。
// 补充平面字符(r > 0xFFFF,如 emoji)经 utf16.EncodeRune 发代理对。
func sendInputUnicode(text string) error {
	for i, r := range text {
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
		if r > 0xFFFF {
			r1, r2 := utf16.EncodeRune(r)
			if err := sendUnicodeRune(uint16(r1)); err != nil {
				return fmt.Errorf("rune %d (#%d hi): %w", r, i, err)
			}
			if err := sendUnicodeRune(uint16(r2)); err != nil {
				return fmt.Errorf("rune %d (#%d lo): %w", r, i, err)
			}
			continue
		}
		if err := sendUnicodeRune(uint16(r)); err != nil {
			return fmt.Errorf("rune %d (#%d): %w", r, i, err)
		}
	}
	return nil
}

// sendInputMouseClick 真实鼠标:绝对归一化虚拟桌面坐标(带 VIRTUALDESK)→ 左键 N 次。
func sendInputMouseClick(x, y, clicks int) error {
	const (
		mouseeventfMove        = 0x0001
		mouseeventfLeftDown    = 0x0002
		mouseeventfLeftUp      = 0x0004
		mouseeventfVirtualDesk = 0x4000
		mouseeventfAbsolute    = 0x8000
	)
	vx := int(int32Call(procGetSystemMetrics, 76)) // SM_XVIRTUALSCREEN
	vy := int(int32Call(procGetSystemMetrics, 77)) // SM_YVIRTUALSCREEN
	cx := int(int32Call(procGetSystemMetrics, 78)) // SM_CXVIRTUALSCREEN
	cy := int(int32Call(procGetSystemMetrics, 79)) // SM_CYVIRTUALSCREEN
	if cx <= 1 || cy <= 1 {
		return errors.New("virtual screen metrics unavailable")
	}
	nx := (x - vx) * 65535 / (cx - 1)
	ny := (y - vy) * 65535 / (cy - 1)
	if nx < 0 {
		nx = 0
	}
	if ny < 0 {
		ny = 0
	}
	if nx > 65535 {
		nx = 65535
	}
	if ny > 65535 {
		ny = 65535
	}
	move := tagMouseInput{
		Type: 0,
		Mi: mouseInput{
			Dx: int32(nx), Dy: int32(ny),
			DwFlags: mouseeventfMove | mouseeventfVirtualDesk | mouseeventfAbsolute,
		},
	}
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

func sendOneMouse(in tagMouseInput) error {
	if n, _, err := procSendInput.Call(1, uintptr(unsafe.Pointer(&in)), unsafe.Sizeof(in)); n == 0 {
		return fmt.Errorf("SendInput blocked: %v", err)
	}
	return nil
}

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

// parseKeyCombo "ctrl+a" → [VK_CONTROL,'A'];字母/数字直接映射 VK,
// 标点等其余单字符经 VkKeyScanW 解析真实 VK(低字节)。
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
			switch {
			case c >= '0' && c <= '9':
				out = append(out, uint16(c))
				continue
			case c >= 'a' && c <= 'z':
				out = append(out, uint16(c-'a'+'A'))
				continue
			case c >= 0x20 && c <= 0x7e:
				r, _, _ := procVkKeyScanW.Call(uintptr(c))
				res := int16(r)
				if res == -1 {
					return nil
				}
				vk := uint16(res & 0xFF)
				if vk == 0 || vk == 0xFF {
					return nil
				}
				out = append(out, vk)
				continue
			}
		}
		return nil
	}
	return out
}

// sendInputCombo 真实键击:修饰键按下 → 主键 down/up → 修饰键逆序释放;
// 任一步失败尽力释放已按下键。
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
