package proto

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestCuFrameRoundtrip(t *testing.T) {
	f, err := NewCuFrame(CuTypeSnapshot, CuSnapshot{Scope: "apps", Pid: 42})
	if err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(f)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `"type":"CU_SNAPSHOT"`) {
		t.Fatalf("envelope type missing: %s", b)
	}
	var back CuFrame
	if err := json.Unmarshal(b, &back); err != nil {
		t.Fatal(err)
	}
	if back.Type != CuTypeSnapshot {
		t.Fatalf("type = %s", back.Type)
	}
	var s CuSnapshot
	if err := json.Unmarshal(back.Payload, &s); err != nil {
		t.Fatal(err)
	}
	if s.Scope != "apps" || s.Pid != 42 {
		t.Fatalf("payload = %+v", s)
	}
}

func TestCuTreeSerialization(t *testing.T) {
	enabled := false
	tree := CuTree{Seq: 7, Apps: []CuApp{{
		Pid: 100, Name: "notepad.exe", Title: "无标题 - 记事本", Hwnd: 0x1010,
		Rect: [4]int{0, 0, 800, 600},
		Root: &CuElement{
			Ref: "e1", Role: "Window", Name: "无标题 - 记事本",
			Children: []*CuElement{
				{Ref: "e2", Role: "Edit", Value: "hello", Enabled: &enabled},
				{Ref: "e3", Role: "Edit", Password: true, Value: "<redacted>", Patterns: []string{"value"}},
			},
		},
	}}}
	b, err := json.Marshal(tree)
	if err != nil {
		t.Fatal(err)
	}
	var back CuTree
	if err := json.Unmarshal(b, &back); err != nil {
		t.Fatal(err)
	}
	if back.Seq != 7 || len(back.Apps) != 1 {
		t.Fatalf("tree = %+v", back)
	}
	root := back.Apps[0].Root
	if root == nil || len(root.Children) != 2 {
		t.Fatalf("root = %+v", root)
	}
	if got := root.Children[1].Value; got != "<redacted>" {
		t.Fatalf("password value must be redacted, got %q", got)
	}
}

func TestCuResultRejection(t *testing.T) {
	r := CuResult{Ref: "e2", Action: "type_text", Ok: false, Code: CuCodePasswordField}
	b, _ := json.Marshal(r)
	if !strings.Contains(string(b), `"code":"CU_PASSWORD_FIELD"`) {
		t.Fatalf("result = %s", b)
	}
}
