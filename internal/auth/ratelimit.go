package auth

import (
	"sync"
	"time"
)

// LoginLimiter bounds failed logins per client IP. It tracks failures inside
// a sliding window and blocks the key for BlockAfter the threshold; a burst
// of concurrent attempts from one key is also capped. Ported in spirit from
// the reference project's server.loginLimiter.
type LoginLimiter struct {
	mu       sync.Mutex
	failures map[string][]time.Time
	blocked  map[string]time.Time
	inflight map[string]int

	maxFailures int
	window      time.Duration
	blockFor    time.Duration
	maxInflight int
	lastSweep   time.Time
	sweepEvery  time.Duration
}

// NewLoginLimiter builds a limiter allowing maxFailures failures per window.
func NewLoginLimiter(maxFailures int, window, blockFor time.Duration) *LoginLimiter {
	return &LoginLimiter{
		failures:    map[string][]time.Time{},
		blocked:     map[string]time.Time{},
		inflight:    map[string]int{},
		maxFailures: maxFailures,
		window:      window,
		blockFor:    blockFor,
		maxInflight: 4,
		sweepEvery:  time.Minute,
	}
}

// Allow reports whether key may attempt a login now. Call Done when the
// attempt finishes to release the in-flight slot.
func (l *LoginLimiter) Allow(key string) bool {
	now := time.Now()
	l.mu.Lock()
	defer l.mu.Unlock()
	l.sweep(now)
	if until, ok := l.blocked[key]; ok {
		if now.Before(until) {
			return false
		}
		delete(l.blocked, key)
		delete(l.failures, key)
	}
	if l.inflight[key] >= l.maxInflight {
		return false
	}
	l.inflight[key]++
	return true
}

// Done releases the in-flight slot.
func (l *LoginLimiter) Done(key string) {
	l.mu.Lock()
	if l.inflight[key] <= 1 {
		delete(l.inflight, key)
	} else {
		l.inflight[key]--
	}
	l.mu.Unlock()
}

// Fail records a failed attempt and blocks the key when over threshold.
func (l *LoginLimiter) Fail(key string) {
	now := time.Now()
	l.mu.Lock()
	defer l.mu.Unlock()
	l.failures[key] = append(l.failures[key], now)
	recent := l.failures[key][:0]
	for _, t := range l.failures[key] {
		if now.Sub(t) <= l.window {
			recent = append(recent, t)
		}
	}
	l.failures[key] = recent
	if len(recent) >= l.maxFailures {
		l.blocked[key] = now.Add(l.blockFor)
		delete(l.failures, key)
	}
}

// RetryAfter reports how long the key must wait before trying again (0 = not blocked).
func (l *LoginLimiter) RetryAfter(key string) time.Duration {
	now := time.Now()
	l.mu.Lock()
	defer l.mu.Unlock()
	if until, ok := l.blocked[key]; ok && now.Before(until) {
		return until.Sub(now)
	}
	return 0
}

func (l *LoginLimiter) sweep(now time.Time) {
	if now.Sub(l.lastSweep) < l.sweepEvery {
		return
	}
	l.lastSweep = now
	for k, ts := range l.failures {
		keep := ts[:0]
		for _, t := range ts {
			if now.Sub(t) <= l.window {
				keep = append(keep, t)
			}
		}
		if len(keep) == 0 {
			delete(l.failures, k)
		} else {
			l.failures[k] = keep
		}
	}
	for k, until := range l.blocked {
		if now.After(until) {
			delete(l.blocked, k)
		}
	}
}
