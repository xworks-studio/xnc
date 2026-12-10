package ratelimit

import (
	"testing"
	"time"
)

func TestLimiterWindowAndReset(t *testing.T) {
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	l := New(3, time.Minute)
	l.now = func() time.Time { return now }

	for i := 0; i < 3; i++ {
		if !l.Allow("1.2.3.4") {
			t.Fatalf("attempt %d should be allowed", i+1)
		}
	}
	if l.Allow("1.2.3.4") {
		t.Fatal("4th attempt in same window must be denied")
	}
	// 不同 key 互不影响。
	if !l.Allow("5.6.7.8") {
		t.Fatal("distinct key should be allowed")
	}
	// 窗口过期后恢复配额。
	now = now.Add(time.Minute)
	if !l.Allow("1.2.3.4") {
		t.Fatal("attempt after window expiry should be allowed")
	}
}

func TestLimiterDisabledWhenNilOrZero(t *testing.T) {
	var nilLim *Limiter
	if !nilLim.Allow("k") {
		t.Fatal("nil limiter must allow")
	}
	zero := New(0, time.Minute)
	if !zero.Allow("k") {
		t.Fatal("zero-limit limiter must allow")
	}
}
