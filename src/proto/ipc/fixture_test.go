package ipc

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"os"
	"testing"
)

func TestXNIPGoldenFixture(t *testing.T) {
	raw, err := os.ReadFile("../../proto-fixtures/fixture-xnip.json")
	if err != nil {
		t.Fatalf("read fixture-xnip.json: %v", err)
	}
	var doc struct {
		V1PingResponse struct {
			Flags      uint8  `json:"flags"`
			MsgType    uint16 `json:"msgType"`
			RequestID  uint32 `json:"requestId"`
			PayloadHex string `json:"payloadHex"`
			WireHex    string `json:"wireHex"`
		} `json:"v1_ping_response"`
		Hello struct {
			PID        uint32 `json:"pid"`
			NonceHex   string `json:"nonceHex"`
			PayloadHex string `json:"payloadHex"`
			WireHex    string `json:"wireHex"`
		} `json:"hello"`
		RFC4231HMAC struct {
			Key    string `json:"key"`
			Data   string `json:"data"`
			MacHex string `json:"macHex"`
		} `json:"rfc4231_hmac"`
		Proof struct {
			SecretHex string `json:"secretHex"`
			NonceHex  string `json:"nonceHex"`
			ProofHex  string `json:"proofHex"`
			WireHex   string `json:"wireHex"`
		} `json:"proof"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("parse fixture-xnip.json: %v", err)
	}

	mustHex := func(s string) []byte {
		t.Helper()
		b, err := hex.DecodeString(s)
		if err != nil {
			t.Fatalf("hex decode %q: %v", s, err)
		}
		return b
	}

	// 1. V1 Ping Response frame
	v1 := doc.V1PingResponse
	f1 := &Frame{
		Flags:       v1.Flags,
		MessageType: v1.MsgType,
		RequestID:   v1.RequestID,
		Payload:     mustHex(v1.PayloadHex),
	}
	wantV1 := mustHex(v1.WireHex)
	if got := f1.Encode(); !bytes.Equal(got, wantV1) {
		t.Fatalf("v1 encode mismatch: got %x want %x", got, wantV1)
	}
	back1, err := Decode(wantV1)
	if err != nil || back1.Flags != v1.Flags || back1.MessageType != v1.MsgType || back1.RequestID != v1.RequestID || !bytes.Equal(back1.Payload, mustHex(v1.PayloadHex)) {
		t.Fatalf("v1 decode mismatch: %+v err=%v", back1, err)
	}

	// 2. Hello frame
	nonce := mustHex(doc.Hello.NonceHex)
	helloPayload := EncodeHello(doc.Hello.PID, nonce)
	if want := mustHex(doc.Hello.PayloadHex); !bytes.Equal(helloPayload, want) {
		t.Fatalf("hello payload mismatch: got %x want %x", helloPayload, want)
	}
	hf := &Frame{MessageType: MsgHello, Payload: helloPayload}
	if got, want := hf.Encode(), mustHex(doc.Hello.WireHex); !bytes.Equal(got, want) {
		t.Fatalf("hello wire mismatch: got %x want %x", got, want)
	}
	gotPID, gotNonce, err := DecodeHello(helloPayload)
	if err != nil || gotPID != doc.Hello.PID || !bytes.Equal(gotNonce, nonce) {
		t.Fatalf("hello decode mismatch: pid=%d nonce=%x err=%v", gotPID, gotNonce, err)
	}

	// 3. RFC 4231 HMAC-SHA256
	mac := Proof([]byte(doc.RFC4231HMAC.Key), []byte(doc.RFC4231HMAC.Data))
	if want := mustHex(doc.RFC4231HMAC.MacHex); !bytes.Equal(mac, want) {
		t.Fatalf("rfc4231 mac mismatch: got %x want %x", mac, want)
	}

	// 4. Proof frame
	pNonce := mustHex(doc.Proof.NonceHex)
	gotProof := Proof(mustHex(doc.Proof.SecretHex), pNonce)
	if want := mustHex(doc.Proof.ProofHex); !bytes.Equal(gotProof, want) {
		t.Fatalf("proof mac mismatch: got %x want %x", gotProof, want)
	}
	pf := &Frame{MessageType: MsgProof, Payload: EncodeProof(gotProof)}
	if got, want := pf.Encode(), mustHex(doc.Proof.WireHex); !bytes.Equal(got, want) {
		t.Fatalf("proof wire mismatch: got %x want %x", got, want)
	}
	backProof, err := DecodeProof(pf.Payload)
	if err != nil || !bytes.Equal(backProof, gotProof) {
		t.Fatalf("proof decode mismatch: got %x want %x err=%v", backProof, gotProof, err)
	}
}
