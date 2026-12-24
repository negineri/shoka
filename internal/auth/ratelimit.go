package auth

import (
	"sync"
	"time"
)

// RateLimiter は IP 毎の認証失敗回数を数え、閾値を超えたら一定時間拒否する。
type RateLimiter struct {
	Max    int
	Window time.Duration

	mu       sync.Mutex
	failures map[string][]time.Time
	now      func() time.Time
}

// NewRateLimiter creates a RateLimiter.
func NewRateLimiter(max int, window time.Duration) *RateLimiter {
	return &RateLimiter{Max: max, Window: window, failures: map[string][]time.Time{}, now: time.Now}
}

func (l *RateLimiter) prune(key string) []time.Time {
	cutoff := l.now().Add(-l.Window)
	fs := l.failures[key]
	i := 0
	for i < len(fs) && fs[i].Before(cutoff) {
		i++
	}
	fs = fs[i:]
	if len(fs) == 0 {
		delete(l.failures, key)
	} else {
		l.failures[key] = fs
	}
	return fs
}

// Blocked は key が拒否対象かを返す。
func (l *RateLimiter) Blocked(key string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.prune(key)) >= l.Max
}

// Fail は失敗を記録する。
func (l *RateLimiter) Fail(key string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.prune(key)
	l.failures[key] = append(l.failures[key], l.now())
	// メモリが際限なく増えないよう、たまに全体を掃除する。
	if len(l.failures) > 10000 {
		for k := range l.failures {
			l.prune(k)
		}
	}
}
