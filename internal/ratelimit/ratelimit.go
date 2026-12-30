// Package ratelimit implements a per-key token bucket limiter.
package ratelimit

import (
	"sync"
	"time"
)

// Limiter allows a sustained rate with short bursts, keyed by an arbitrary
// string (user id, API key, IP, ...). A nil *Limiter allows everything.
type Limiter struct {
	rate        float64 // tokens per second
	burst       float64
	idleTTL     time.Duration
	now         func() time.Time
	mu          sync.Mutex
	buckets     map[string]*bucket
	lastCleanup time.Time
}

type bucket struct {
	tokens   float64
	last     time.Time
	lastSeen time.Time
}

// New builds a limiter allowing perMinute requests per key with the given
// burst capacity. A non-positive perMinute disables limiting (returns nil).
func New(perMinute, burst int) *Limiter {
	if perMinute <= 0 {
		return nil
	}
	if burst <= 0 {
		burst = perMinute
	}
	return &Limiter{
		rate:        float64(perMinute) / 60.0,
		burst:       float64(burst),
		idleTTL:     10 * time.Minute,
		now:         time.Now,
		buckets:     make(map[string]*bucket),
		lastCleanup: time.Now(),
	}
}

// Enabled reports whether the limiter actually limits anything.
func (l *Limiter) Enabled() bool { return l != nil && l.rate > 0 }

// Allow consumes one token for key. When the key is out of tokens it returns
// false and a hint for how long the caller should wait before retrying.
func (l *Limiter) Allow(key string) (bool, time.Duration) {
	if !l.Enabled() {
		return true, 0
	}
	now := l.now()

	l.mu.Lock()
	defer l.mu.Unlock()

	l.cleanupLocked(now)

	b := l.buckets[key]
	if b == nil {
		b = &bucket{tokens: l.burst, last: now}
		l.buckets[key] = b
	}
	elapsed := now.Sub(b.last).Seconds()
	if elapsed > 0 {
		b.tokens += elapsed * l.rate
		if b.tokens > l.burst {
			b.tokens = l.burst
		}
		b.last = now
	}
	b.lastSeen = now
	if b.tokens >= 1 {
		b.tokens--
		return true, 0
	}
	waitSec := (1 - b.tokens) / l.rate
	if waitSec < 0.001 {
		waitSec = 0.001
	}
	return false, time.Duration(waitSec * float64(time.Second))
}

// cleanupLocked drops buckets that have been idle for a while so the map does
// not grow without bound when keyed by user or IP.
func (l *Limiter) cleanupLocked(now time.Time) {
	if since := now.Sub(l.lastCleanup); since >= 0 && since < time.Minute && len(l.buckets) < 10000 {
		return
	}
	l.lastCleanup = now
	for k, b := range l.buckets {
		if now.Sub(b.lastSeen) > l.idleTTL {
			delete(l.buckets, k)
		}
	}
}

// Reset drops all recorded state (useful in tests).
func (l *Limiter) Reset() {
	if l == nil {
		return
	}
	l.mu.Lock()
	l.buckets = make(map[string]*bucket)
	l.mu.Unlock()
}
