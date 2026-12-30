package ratelimit

import (
	"testing"
	"time"
)

func TestLimiterBurstAndRefill(t *testing.T) {
	now := time.Unix(1000, 0)
	l := New(60, 2) // 1 token/second, burst 2
	l.now = func() time.Time { return now }

	if ok, _ := l.Allow("u1"); !ok {
		t.Fatal("first request should pass")
	}
	if ok, _ := l.Allow("u1"); !ok {
		t.Fatal("second request (burst) should pass")
	}
	ok, retry := l.Allow("u1")
	if ok {
		t.Fatal("third immediate request should be limited")
	}
	if retry < 500*time.Millisecond || retry > time.Second {
		t.Errorf("retry after = %v, want ~1s", retry)
	}
	// Other keys are independent.
	if ok, _ := l.Allow("u2"); !ok {
		t.Fatal("other key should pass")
	}

	now = now.Add(time.Second)
	if ok, _ := l.Allow("u1"); !ok {
		t.Fatal("token should have refilled after 1s")
	}
	if ok, _ := l.Allow("u1"); ok {
		t.Fatal("only one token should have refilled")
	}

	// Burst cap: after a long idle period no more than burst tokens accumulate.
	now = now.Add(time.Hour)
	for i := 0; i < 2; i++ {
		if ok, _ := l.Allow("u1"); !ok {
			t.Fatalf("burst token %d should be available", i)
		}
	}
	if ok, _ := l.Allow("u1"); ok {
		t.Fatal("tokens must not exceed burst")
	}
}

func TestLimiterDisabledAndNil(t *testing.T) {
	if New(0, 10) != nil {
		t.Fatal("perMinute<=0 should return nil")
	}
	var l *Limiter
	if l.Enabled() {
		t.Fatal("nil limiter must be disabled")
	}
	for i := 0; i < 100; i++ {
		if ok, _ := l.Allow("k"); !ok {
			t.Fatal("nil limiter must allow everything")
		}
	}
	l.Reset() // must not panic
}

func TestLimiterCleanup(t *testing.T) {
	now := time.Unix(0, 0)
	l := New(60, 1)
	l.now = func() time.Time { return now }
	l.Allow("old")
	now = now.Add(30 * time.Minute)
	l.Allow("new")
	l.mu.Lock()
	_, hasOld := l.buckets["old"]
	l.mu.Unlock()
	if hasOld {
		t.Error("idle bucket should have been cleaned up")
	}
}
