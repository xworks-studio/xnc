//go:build windows

// password_local_test.go — 密码红线本地验收(非 CI,需交互桌面):弹
// WinForms 密码框,遍历找 IsPassword 元素,断言 (1) 快照 value 恒
// <redacted> (2) 对其 type_text 被平台层拒绝 CU_PASSWORD_FIELD
// (spec §11.4)。
package main

import (
	"os"
	"os/exec"

	"github.com/go-ole/go-ole"
	"syscall"
	"testing"
	"time"
	"unsafe"

	"xnc/proto"
)

func TestPasswordRedlineLocal(t *testing.T) {
	// opt-in:真桌面探针(枚举窗口/弹 WinForms 对话框)——CI 的 Windows
	// runner 是交互会话,COM 能初始化、跳过条件不会触发,必须显式
	// XNC_UIA_LOCAL=1 才跑(2026-11-13 审查:防环境耦合 flake)。
	if os.Getenv("XNC_UIA_LOCAL") != "1" {
		t.Skip("local desktop probe: set XNC_UIA_LOCAL=1 to run")
	}
	bi, err := newBackend()
	if err != nil {
		t.Skipf("backend init failed: %v", err)
	}
	b := bi.(*uiaBackend)

	script := `Add-Type -AssemblyName System.Windows.Forms;` +
		`$f=New-Object Windows.Forms.Form; $f.Text='CU-LOCAL-PWPROBE';` +
		`$f.Size=New-Object Drawing.Size(340,130);` +
		`$t=New-Object Windows.Forms.TextBox; $t.UseSystemPasswordChar=$true;` +
		`$t.Location=New-Object Drawing.Point(10,20); $t.Size=New-Object Drawing.Size(300,25);` +
		`$f.Controls.Add($t); [void]$f.ShowDialog()`
	cmd := exec.Command("powershell", "-NoProfile", "-WindowStyle", "Hidden", "-Command", script)
	if err := cmd.Start(); err != nil {
		t.Fatalf("start probe: %v", err)
	}
	defer func() { _ = cmd.Process.Kill() }()
	time.Sleep(2500 * time.Millisecond)

	apps, aerr := b.apps(0)
	if aerr != nil {
		t.Fatalf("apps: %v", aerr)
	}
	var probe *proto.CuApp
	for i := range apps {
		if apps[i].Title == "CU-LOCAL-PWPROBE" {
			probe = &apps[i]
			break
		}
	}
	if probe == nil {
		t.Fatal("probe window not found")
	}

	// 快照路径:value redact 断言
	rem := 100
	root, _, werr := b.walk(*probe, &rem, func(h any, rid string, rect [4]int, hwnd uint64) string { return "e" })
	if werr != nil || root == nil {
		t.Fatalf("walk: %v", werr)
	}
	var pwNode *proto.CuElement
	var find func(n *proto.CuElement)
	find = func(n *proto.CuElement) {
		if n == nil {
			return
		}
		if n.Password && pwNode == nil {
			pwNode = n
		}
		for _, c := range n.Children {
			find(c)
		}
	}
	find(root)
	if pwNode == nil {
		t.Fatal("no IsPassword element in probe window")
	}
	t.Logf("snapshot: password element role=%s value=%q", pwNode.Role, pwNode.Value)
	if pwNode.Value != "<redacted>" {
		t.Fatalf("snapshot password value must be <redacted>, got %q", pwNode.Value)
	}

	// act 路径:同包直走 walker 找密码元素句柄,再经 b.act 断言拒绝
	var pwHandle any
	var elRaw *ole.IUnknown
	if hr, _, _ := syscall.SyscallN(b.uia.vt().ElementFromHandle,
		uintptr(unsafe.Pointer(b.uia.unk)), uintptr(probe.Hwnd), uintptr(unsafe.Pointer(&elRaw))); hr != 0 {
		t.Fatalf("ElementFromHandle hr=0x%x", hr)
	}
	el := &uiaElement{unk: elRaw}
	// BFS 全遍历找 IsPassword 句柄:
	queue := []*uiaElement{el}
	for len(queue) > 0 && pwHandle == nil {
		cur := queue[0]
		queue = queue[1:]
		if pw, _ := cur.boolProp(cur.evt().get_CurrentIsPassword, "CurrentIsPassword"); pw {
			pwHandle = cur
			break
		}
		var childRaw *ole.IUnknown
		if hr, _, _ := syscall.SyscallN(b.walker.pvt().Slot4,
			uintptr(unsafe.Pointer(b.walker.unk)), uintptr(unsafe.Pointer(cur.unk)), uintptr(unsafe.Pointer(&childRaw))); hr == 0 && childRaw != nil {
			for cr := childRaw; cr != nil && pwHandle == nil; {
				var nextRaw *ole.IUnknown
				nhr, _, _ := syscall.SyscallN(b.walker.pvt().Slot6,
					uintptr(unsafe.Pointer(b.walker.unk)), uintptr(unsafe.Pointer(cr)), uintptr(unsafe.Pointer(&nextRaw)))
				queue = append(queue, &uiaElement{unk: cr})
				if nhr != 0 || nextRaw == nil {
					break
				}
				cr = nextRaw
			}
		}
	}
	if pwHandle == nil {
		t.Fatal("password handle not found via walker BFS")
	}
	res := b.act(pwHandle, cuRefEntry{}, proto.CuAct{Action: "type_text", Text: "secret123"}, false)
	t.Logf("act on password element: ok=%v code=%s detail=%s", res.Ok, res.Code, res.Detail)
	if res.Ok || res.Code != proto.CuCodePasswordField {
		t.Fatalf("want CU_PASSWORD_FIELD rejection, got %+v", res)
	}
}
