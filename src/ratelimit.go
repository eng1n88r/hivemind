package main

import (
	"net/netip"
	"sync"
	"time"
)

const (
	tokenFailMax     = 20
	tokenFailWindow  = 5 * time.Minute
	tokenLockFor     = time.Minute
	tokenLimiterKeys = 4096
)

// loginLimiter throttles failed token checks per client address. After max
// failures inside window the address is locked for lock; memory is capped at
// maxKeys entries, oldest evicted first.
type loginLimiter struct {
	mu       sync.Mutex
	max      int
	window   time.Duration
	lock     time.Duration
	maxKeys  int
	now      func() time.Time
	failures map[string]*failWindow
}

type failWindow struct {
	count       int
	start       time.Time
	last        time.Time
	lockedUntil time.Time
}

func newLoginLimiter(max int, window, lock time.Duration) *loginLimiter {
	return &loginLimiter{
		max:      max,
		window:   window,
		lock:     lock,
		maxKeys:  tokenLimiterKeys,
		now:      time.Now,
		failures: make(map[string]*failWindow),
	}
}

func limiterKey(ip string) string {
	addr, err := netip.ParseAddr(ip)
	if err != nil {
		return ip
	}
	addr = addr.Unmap()
	if addr.Is6() {
		if p, err := addr.Prefix(64); err == nil {
			return p.String()
		}
	}
	return addr.String()
}

func (l *loginLimiter) lockedFor(ip string) time.Duration {
	l.mu.Lock()
	defer l.mu.Unlock()
	w, ok := l.failures[limiterKey(ip)]
	if !ok {
		return 0
	}
	if left := w.lockedUntil.Sub(l.now()); left > 0 {
		return left
	}
	return 0
}

func (l *loginLimiter) fail(ip string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	key := limiterKey(ip)
	w, ok := l.failures[key]
	if !ok {
		l.evictLocked(now)
		w = &failWindow{start: now}
		l.failures[key] = w
	}
	if now.Sub(w.start) > l.window {
		w.count, w.start = 0, now
	}
	w.count++
	w.last = now
	if w.count >= l.max {
		w.lockedUntil = now.Add(l.lock)
		w.count, w.start = 0, now
		return true
	}
	return false
}

func (l *loginLimiter) evictLocked(now time.Time) {
	if len(l.failures) < l.maxKeys {
		return
	}
	for key, w := range l.failures {
		if now.Sub(w.last) > l.window && !now.Before(w.lockedUntil) {
			delete(l.failures, key)
		}
	}
	for len(l.failures) >= l.maxKeys {
		oldestKey, oldest := "", time.Time{}
		for key, w := range l.failures {
			if oldestKey == "" || w.last.Before(oldest) {
				oldestKey, oldest = key, w.last
			}
		}
		delete(l.failures, oldestKey)
	}
}

func (l *loginLimiter) size() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.failures)
}
