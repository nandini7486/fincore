package ratelimit_test

import (
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nandini7486/fincore/backend/internal/ratelimit"
)

type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) now() time.Time      { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *clock) add(d time.Duration) { c.mu.Lock(); c.t = c.t.Add(d); c.mu.Unlock() }

func newClock() *clock { return &clock{t: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)} }

func TestBurstThenRefill(t *testing.T) {
	c := newClock()
	l := ratelimit.New(2, 5, 100).WithClock(c.now) // 2/s, burst 5
	for i := 0; i < 5; i++ {
		if ok, _ := l.Allow("k"); !ok {
			t.Fatalf("request %d of the burst refused", i+1)
		}
	}
	ok, wait := l.Allow("k")
	if ok || wait != 500*time.Millisecond {
		t.Fatalf("6th request: ok=%v wait=%v, want refused with 500ms", ok, wait)
	}
	c.add(499 * time.Millisecond)
	if ok, _ := l.Allow("k"); ok {
		t.Fatal("allowed before a token refilled")
	}
	c.add(2 * time.Millisecond) // total 501ms since empty
	if ok, _ := l.Allow("k"); !ok {
		t.Fatal("refused after a token refilled")
	}
	// A long idle period refills to the burst, never beyond it.
	c.add(time.Hour)
	n := 0
	for {
		if ok, _ := l.Allow("k"); !ok {
			break
		}
		n++
	}
	if n != 5 {
		t.Fatalf("after an hour idle allowed %d, want burst 5", n)
	}
}

func TestKeysAreIndependent(t *testing.T) {
	l := ratelimit.New(1, 1, 100).WithClock(newClock().now)
	if ok, _ := l.Allow("alice"); !ok {
		t.Fatal("alice refused")
	}
	if ok, _ := l.Allow("alice"); ok {
		t.Fatal("alice allowed twice")
	}
	if ok, _ := l.Allow("bob"); !ok {
		t.Fatal("bob refused because of alice")
	}
}

// A client cycling through a million keys cannot grow memory past MaxKeys.
func TestMemoryIsBounded(t *testing.T) {
	l := ratelimit.New(1, 1, 1000).WithClock(newClock().now)
	for i := 0; i < 1_000_000; i++ {
		l.Allow(fmt.Sprintf("10.%d.%d.%d", i>>16&255, i>>8&255, i&255))
	}
	if n := l.Len(); n != 1000 {
		t.Fatalf("buckets = %d, want 1000", n)
	}
	if e := l.Evicted(); e != 999_000 {
		t.Fatalf("evicted = %d, want 999000", e)
	}
}

// Eviction removes the least recently used key, not a busy one.
func TestEvictsLeastRecentlyUsed(t *testing.T) {
	l := ratelimit.New(0.001, 1, 2).WithClock(newClock().now)
	l.Allow("busy") // empties busy's bucket
	l.Allow("idle")
	l.Allow("busy") // busy is now the most recent
	l.Allow("new")  // evicts idle, not busy
	if ok, _ := l.Allow("busy"); ok {
		t.Fatal("busy's bucket was reset by eviction: an attacker could flush a victim's limit")
	}
}

func TestDisabled(t *testing.T) {
	for _, l := range []*ratelimit.Limiter{ratelimit.New(0, 10, 10), ratelimit.New(10, 0, 10), nil} {
		for i := 0; i < 1000; i++ {
			if ok, _ := l.Allow("k"); !ok {
				t.Fatal("a disabled limiter refused a request")
			}
		}
	}
}

// Under concurrent use exactly burst requests get through (no lost or
// double-counted tokens). Run with -race.
func TestConcurrentAllowIsExact(t *testing.T) {
	l := ratelimit.New(0.000001, 100, 10).WithClock(newClock().now)
	var allowed atomic.Int64
	var wg sync.WaitGroup
	for g := 0; g < 50; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 20; i++ {
				if ok, _ := l.Allow("k"); ok {
					allowed.Add(1)
				}
			}
		}()
	}
	wg.Wait()
	if n := allowed.Load(); n != 100 {
		t.Fatalf("allowed %d of 1000 concurrent requests, want exactly the burst of 100", n)
	}
}

func TestRetryAfterSeconds(t *testing.T) {
	for d, want := range map[time.Duration]int{0: 1, time.Millisecond: 1, time.Second: 1, 1001 * time.Millisecond: 2, 59 * time.Second: 59} {
		if got := ratelimit.RetryAfterSeconds(d); got != want {
			t.Errorf("RetryAfterSeconds(%v) = %d, want %d", d, got, want)
		}
	}
}

func TestRefund(t *testing.T) {
	l := ratelimit.New(0.000001, 2, 10).WithClock(newClock().now)
	l.Allow("k")
	l.Allow("k")
	if ok, _ := l.Allow("k"); ok {
		t.Fatal("allowed past the burst")
	}
	l.Refund("k")
	if ok, _ := l.Allow("k"); !ok {
		t.Fatal("refunded token not usable")
	}
	// Refunds never raise a bucket above its burst.
	for i := 0; i < 10; i++ {
		l.Refund("other")
	}
	n := 0
	for {
		if ok, _ := l.Allow("other"); !ok {
			break
		}
		n++
	}
	if n != 2 {
		t.Fatalf("after 10 refunds allowed %d, want the burst of 2", n)
	}
	var nilLimiter *ratelimit.Limiter
	nilLimiter.Refund("k") // must not panic
}
