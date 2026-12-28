package neutrino

import (
	"sync"
	"time"
)

// waitLogLimiter rate-limits repeated waiting-state logs by key. Background loops retry on
// short tickers, so the same waiting condition must not emit a log line on every tick.
// Each entry carries its own expiry so pruning a short-interval key never drops a longer-interval one.
type waitLogLimiter struct {
	mu   sync.Mutex
	last map[string]time.Time // key -> expiresAt
}

const waitLogLimiterMaxEntries = 256

func (l *waitLogLimiter) allow(key string, interval time.Duration) bool {
	if l == nil || interval <= 0 {
		return true
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	now := time.Now()
	if l.last == nil {
		l.last = make(map[string]time.Time)
	}
	for k, expiresAt := range l.last {
		if !now.Before(expiresAt) {
			delete(l.last, k)
		}
	}
	if expiresAt, ok := l.last[key]; ok && now.Before(expiresAt) {
		return false
	}
	l.last[key] = now.Add(interval)
	if len(l.last) > waitLogLimiterMaxEntries {
		var oldestKey string
		var oldest time.Time
		first := true
		for k, expiresAt := range l.last {
			if first || expiresAt.Before(oldest) {
				oldestKey, oldest, first = k, expiresAt, false
			}
		}
		if oldestKey != "" {
			delete(l.last, oldestKey)
		}
	}
	return true
}

// allowLog reports whether a rate-limited log line for key may be emitted now.
func (n *neutrinoClient) allowLog(key string, interval time.Duration) bool {
	if n == nil {
		return true
	}
	return n.waitLogs.allow(key, interval)
}
