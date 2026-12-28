package rgb20

import (
	"time"
)

const adapterLogLimiterMaxEntries = 256

// allowLog rate-limits repeated background logs by key (bounded map with per-entry expiry).
func (a *Adapter) allowLog(key string, interval time.Duration) bool {
	if a == nil || interval <= 0 {
		return true
	}
	a.logMu.Lock()
	defer a.logMu.Unlock()
	now := time.Now()
	if a.lastLog == nil {
		a.lastLog = make(map[string]time.Time)
	}
	for k, expiresAt := range a.lastLog {
		if !now.Before(expiresAt) {
			delete(a.lastLog, k)
		}
	}
	if expiresAt, ok := a.lastLog[key]; ok && now.Before(expiresAt) {
		return false
	}
	a.lastLog[key] = now.Add(interval)
	if len(a.lastLog) > adapterLogLimiterMaxEntries {
		var oldestKey string
		var oldest time.Time
		first := true
		for k, expiresAt := range a.lastLog {
			if first || expiresAt.Before(oldest) {
				oldestKey, oldest, first = k, expiresAt, false
			}
		}
		if oldestKey != "" {
			delete(a.lastLog, oldestKey)
		}
	}
	return true
}
