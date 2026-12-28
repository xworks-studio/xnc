package rtv

import (
	"encoding/hex"
	"encoding/json"
	"os"
	"testing"
)

func TestMVP1GoldenFixture(t *testing.T) {
	raw, err := os.ReadFile("../proto-fixtures/fixture-mvp1.json")
	if err != nil {
		t.Fatalf("read fixture-mvp1.json: %v", err)
	}
	var doc struct {
		Cases []struct {
			Name          string `json:"name"`
			CaptureUnixUs uint64 `json:"captureUnixUs"`
			HeaderHex     string `json:"headerHex"`
		} `json:"cases"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("parse fixture-mvp1.json: %v", err)
	}
	if len(doc.Cases) == 0 {
		t.Fatal("empty fixture cases")
	}
	for _, c := range doc.Cases {
		hdr, err := hex.DecodeString(c.HeaderHex)
		if err != nil {
			t.Fatalf("%s: decode hex: %v", c.Name, err)
		}
		got, ok := parseCaptureUnixUs(hdr)
		if !ok {
			t.Fatalf("%s: parseCaptureUnixUs rejected valid header", c.Name)
		}
		if got != c.CaptureUnixUs {
			t.Fatalf("%s: captureUnixUs=%d want %d", c.Name, got, c.CaptureUnixUs)
		}
	}
	if _, ok := parseCaptureUnixUs(make([]byte, 33)); ok {
		t.Fatal("short buffer must be rejected")
	}
	if _, ok := parseCaptureUnixUs(make([]byte, 34)); ok {
		t.Fatal("bad magic must be rejected")
	}
}
