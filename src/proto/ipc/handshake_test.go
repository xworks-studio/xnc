package ipc

import (
	"bytes"
	"encoding/hex"
	"io"
	"net"
	"testing"
)

func TestProofRFC4231VectorV2(t *testing.T) {
	got := Proof([]byte("Jefe"), []byte("what do ya want for nothing?"))
	want := "5bdcc146bf60754e6a042426089575c75a003f089d2739839dec58b964ec3843"
	if hex.EncodeToString(got) != want {
		t.Fatalf("HMAC vector mismatch: %x", got)
	}
	if !VerifyProof([]byte("Jefe"), []byte("what do ya want for nothing?"), got) {
		t.Fatal("VerifyProof should accept correct proof")
	}
	bad := append([]byte(nil), got...)
	bad[0] ^= 1
	if VerifyProof([]byte("Jefe"), []byte("what do ya want for nothing?"), bad) {
		t.Fatal("VerifyProof must reject tampered proof")
	}
	if VerifyProof([]byte("wrong"), []byte("what do ya want for nothing?"), got) {
		t.Fatal("VerifyProof must reject wrong secret")
	}
}

func TestHelloPayloadRoundTrip(t *testing.T) {
	nonce := NewNonce()
	if len(nonce) != NonceSize {
		t.Fatalf("nonce size %d", len(nonce))
	}
	pid, back, err := DecodeHello(EncodeHello(1234, nonce))
	if err != nil || pid != 1234 || !bytes.Equal(back, nonce) {
		t.Fatalf("hello round-trip: %v %d", err, pid)
	}
	p2, n2, proof, err := DecodeHelloProof(EncodeHelloProof(5678, nonce, Proof(nonce, nonce)))
	if err != nil || p2 != 5678 || !bytes.Equal(n2, nonce) || len(proof) != ProofSize {
		t.Fatalf("hello_proof round-trip: %v", err)
	}
	prf, err := DecodeProof(EncodeProof(proof))
	if err != nil || !bytes.Equal(prf, proof) {
		t.Fatalf("proof round-trip: %v", err)
	}
	for _, tc := range []struct {
		name string
		f    func() error
	}{
		{"hello short", func() error { _, _, err := DecodeHello(make([]byte, 4)); return err }},
		{"hello_proof short", func() error { _, _, _, err := DecodeHelloProof(make([]byte, 20)); return err }},
		{"proof short", func() error { _, err := DecodeProof(make([]byte, 31)); return err }},
	} {
		if tc.f() == nil {
			t.Fatalf("%s: want error", tc.name)
		}
	}
}

func TestMutualHandshake(t *testing.T) {
	secret := []byte("0123456789abcdef0123456789abcdef")

	t.Run("ok", func(t *testing.T) {
		c, s := net.Pipe()
		defer c.Close()
		defer s.Close()

		srvErr := make(chan error, 1)
		var srvPeer uint32
		go func() {
			var err error
			srvPeer, err = ServerHandshake(s, secret, 2002)
			srvErr <- err
		}()
		cliPeer, err := ClientHandshake(c, secret, 1001)
		if err != nil {
			t.Fatalf("client handshake: %v", err)
		}
		if err := <-srvErr; err != nil {
			t.Fatalf("server handshake: %v", err)
		}
		if cliPeer != 2002 || srvPeer != 1001 {
			t.Fatalf("peer PIDs mismatch: cliPeer=%d srvPeer=%d", cliPeer, srvPeer)
		}
	})

	t.Run("wrong secret", func(t *testing.T) {
		c, s := net.Pipe()
		defer c.Close()
		defer s.Close()

		srvErr := make(chan error, 1)
		go func() {
			_, err := ServerHandshake(s, []byte("wrong-secret-0123456789abcdef012"), 2002)
			srvErr <- err
			_ = s.Close()
		}()
		if _, err := ClientHandshake(c, secret, 1001); err == nil {
			t.Fatal("client handshake should fail on wrong secret")
		}
		_ = c.Close() // 立即关客户端，防止 ServerHandshake 阻塞在 ReadFrame(s) 死锁
		if err := <-srvErr; err == nil && err != io.EOF {
			t.Fatal("server handshake should fail on wrong secret")
		}
	})

	t.Run("tampered proof frame", func(t *testing.T) {
		c, s := net.Pipe()
		defer c.Close()
		defer s.Close()

		srvErr := make(chan error, 1)
		go func() {
			_, err := ServerHandshake(s, secret, 2002)
			srvErr <- err
			_ = s.Close()
		}()
		myNonce := NewNonce()
		if err := WriteFrame(c, &Frame{MessageType: MsgHello, Payload: EncodeHello(1001, myNonce)}); err != nil {
			t.Fatal(err)
		}
		if _, err := ReadFrame(c); err != nil {
			t.Fatal(err)
		}
		bad := make([]byte, ProofSize)
		bad[0] = 0xAA
		if err := WriteFrame(c, &Frame{MessageType: MsgProof, Payload: EncodeProof(bad)}); err != nil {
			t.Fatal(err)
		}
		_ = c.Close()
		if err := <-srvErr; err == nil {
			t.Fatal("server handshake should reject tampered proof")
		}
	})
}
