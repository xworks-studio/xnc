package main

import (
	"encoding/hex"
	"encoding/json"
	"os"
	"testing"
)

func TestMVP1GoldenFixture(t *testing.T) {
	raw, err := os.ReadFile("../../proto-fixtures/fixture-mvp1.json")
	if err != nil {
		t.Fatalf("read fixture-mvp1.json: %v", err)
	}
	var doc struct {
		Cases []struct {
			Name          string `json:"name"`
			Flags         uint8  `json:"flags"`
			BlockIdx      uint8  `json:"blockIdx"`
			ShardIndex    uint16 `json:"shardIndex"`
			DataShards    uint16 `json:"dataShards"`
			ParityShards  uint16 `json:"parityShards"`
			BlockTotal    uint32 `json:"blockTotal"`
			FrameIndex    uint32 `json:"frameIndex"`
			CodecID       uint8  `json:"codecId"`
			Keyframe      bool   `json:"keyframe"`
			CaptureUnixUs uint64 `json:"captureUnixUs"`
			PayloadLen    uint16 `json:"payloadLen"`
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
		got, ok := parseHdr(hdr)
		if !ok {
			t.Fatalf("%s: parseHdr rejected valid header", c.Name)
		}
		if got.flags != c.Flags ||
			got.blockIdx != c.BlockIdx ||
			got.shardIndex != c.ShardIndex ||
			got.dataShards != c.DataShards ||
			got.parityShards != c.ParityShards ||
			got.blockTotal != c.BlockTotal ||
			got.frameIndex != c.FrameIndex ||
			got.codecID != c.CodecID ||
			got.keyframe != c.Keyframe ||
			got.captureUs != c.CaptureUnixUs ||
			got.payloadLen != c.PayloadLen {
			t.Fatalf("%s: mismatch got=%+v want=%+v", c.Name, got, c)
		}
	}
	if _, ok := parseHdr(make([]byte, hdrLen-1)); ok {
		t.Fatal("short buffer must be rejected")
	}
	if _, ok := parseHdr(make([]byte, hdrLen)); ok {
		t.Fatal("bad magic must be rejected")
	}
}
