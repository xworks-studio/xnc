package rtv

import (
	"sync"
	"testing"
	"time"
)

// TestVerifierConcurrentSetKeysAndVerify：回归密钥轮换并发竞态——Verify
// 与 SetKeys 并发执行时不得在 -race 下触发 slice header 数据竞态。
func TestVerifierConcurrentSetKeysAndVerify(t *testing.T) {
	p1, err := GenerateSigningKey()
	if err != nil {
		t.Fatal(err)
	}
	p2, err := GenerateSigningKey()
	if err != nil {
		t.Fatal(err)
	}
	s1 := NewSignerFromKey(p1)
	s2 := NewSignerFromKey(p2)

	v, err := NewVerifier([]string{s1.PublicKeyHex()})
	if err != nil {
		t.Fatal(err)
	}
	tok1, err := s1.ViewerTicket("s-1", "n-1", EmbeddedRelayID, "u1", true, true, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	tok2, err := s2.ViewerTicket("s-2", "n-1", EmbeddedRelayID, "u2", true, true, time.Hour)
	if err != nil {
		t.Fatal(err)
	}

	var wg sync.WaitGroup
	wg.Add(3)
	go func() {
		defer wg.Done()
		for i := 0; i < 200; i++ {
			if i%2 == 0 {
				_ = v.SetKeys([]string{s1.PublicKeyHex(), s2.PublicKeyHex()})
			} else {
				_ = v.SetKeys([]string{s2.PublicKeyHex(), s1.PublicKeyHex()})
			}
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < 200; i++ {
			if _, err := v.Verify(tok1); err != nil {
				t.Errorf("verify tok1 failed: %v", err)
				return
			}
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < 200; i++ {
			_, _ = v.Verify(tok2)
		}
	}()
	wg.Wait()
}

// TestServerConcurrentRelayID：回归外部 relay 首注册回填 RelayID 与并发
// 鉴权/读取之间的原子可见性。
func TestServerConcurrentRelayID(t *testing.T) {
	priv, err := GenerateSigningKey()
	if err != nil {
		t.Fatal(err)
	}
	signer := NewSignerFromKey(priv)
	verifier, err := NewVerifier([]string{signer.PublicKeyHex()})
	if err != nil {
		t.Fatal(err)
	}
	srv := New(Options{}, DevSelfSigned(), &SimpleHost{Verifier: verifier}, nil)
	tok := signer.HostTicketFor("node-1", "rl-assigned")

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		for i := 0; i < 200; i++ {
			srv.SetRelayID("rl-assigned")
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < 200; i++ {
			_ = srv.RelayID()
			_ = srv.validateHostHello("node-1", tok)
		}
	}()
	wg.Wait()
	if got := srv.RelayID(); got != "rl-assigned" {
		t.Fatalf("RelayID = %q, want rl-assigned", got)
	}
}
