// Package ratelimit 提供无外部依赖的内存固定窗口限流器，用于登录与
// enrollment token 入口的防爆破保护。内置惰性淘汰，防止恶意 IP 喷射导致
// 内存无限增长。
package ratelimit

import (
	"sync"
	"time"
)

type bucket struct {
	count int
	reset time.Time
}

// Limiter 按 key 统计固定窗口内的请求次数（并发安全）。
type Limiter struct {
	limit      int
	window     time.Duration
	maxEntries int
	now        func() time.Time

	mu      sync.Mutex
	buckets map[string]*bucket
	lastGC  time.Time
}

// New 构造限流器：每 window 允许最多 limit 次（≤0 视为不限流）。
func New(limit int, window time.Duration) *Limiter {
	return &Limiter{
		limit:      limit,
		window:     window,
		maxEntries: 10_000,
		now:        time.Now,
		buckets:    map[string]*bucket{},
		lastGC:     time.Now(),
	}
}

// Allow 检查并消耗一次配额；返回 false 表示触发限流（调用方回 429）。
func (l *Limiter) Allow(key string) bool {
	if l == nil || l.limit <= 0 || l.window <= 0 {
		return true
	}
	now := l.now()
	l.mu.Lock()
	defer l.mu.Unlock()

	// 周期或高水位惰性清理过期桶，保证内存有界。
	if now.Sub(l.lastGC) >= l.window || len(l.buckets) >= l.maxEntries {
		for k, b := range l.buckets {
			if !now.Before(b.reset) {
				delete(l.buckets, k)
			}
		}
		l.lastGC = now
		// 极端喷射下若仍满，直接清空避免 OOM（宁可放宽一次也不可拖垮进程）。
		if len(l.buckets) >= l.maxEntries {
			l.buckets = map[string]*bucket{}
		}
	}

	b, ok := l.buckets[key]
	if !ok || !now.Before(b.reset) {
		l.buckets[key] = &bucket{count: 1, reset: now.Add(l.window)}
		return true
	}
	if b.count >= l.limit {
		return false
	}
	b.count++
	return true
}
