// Package ratelimit is a bounded, in-memory token-bucket limiter keyed by a
// string (a client IP or a user ID).
//
// Each key has a bucket holding up to Burst tokens that refills at Rate
// tokens per second; a request takes one token or is refused with the time
// until one is available. Memory is bounded: at most MaxKeys buckets are
// kept, and the least recently used is evicted when a new key arrives, so a
// client cycling through IP addresses cannot grow the map without limit.
//
// State is per process. With several API replicas each enforces its own
// limit (see ADR 0006).
package ratelimit

import (
	"container/list"
	"math"
	"sync"
	"time"
)

// Limiter is safe for concurrent use. A nil *Limiter allows everything.
type Limiter struct {
	rate    float64 // tokens per second
	burst   float64
	maxKeys int
	now     func() time.Time

	mu      sync.Mutex
	buckets map[string]*list.Element
	lru     *list.List // front = most recently used
	evicted uint64
}

type bucket struct {
	key    string
	tokens float64
	last   time.Time
}

// New returns a limiter allowing perSecond requests per key on average, with
// bursts of up to burst. It returns nil (no limit) if perSecond or burst is
// not positive.
func New(perSecond float64, burst, maxKeys int) *Limiter {
	if perSecond <= 0 || burst <= 0 {
		return nil
	}
	if maxKeys < 1 {
		maxKeys = 1
	}
	return &Limiter{
		rate: perSecond, burst: float64(burst), maxKeys: maxKeys, now: time.Now,
		buckets: make(map[string]*list.Element), lru: list.New(),
	}
}

// WithClock replaces the time source (tests).
func (l *Limiter) WithClock(now func() time.Time) *Limiter {
	l.now = now
	return l
}

// Allow takes one token for key. If none is available it returns false and
// how long until one will be.
func (l *Limiter) Allow(key string) (bool, time.Duration) {
	if l == nil {
		return true, 0
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	b := l.get(key)
	if b.tokens >= 1 {
		b.tokens--
		return true, 0
	}
	wait := time.Duration(math.Ceil((1 - b.tokens) / l.rate * float64(time.Second)))
	return false, wait
}

// Refund returns one token to key's bucket (never above the burst). It
// lets a caller reserve a token before an expensive check and give it back
// if the check succeeds, which keeps the count exact under concurrency:
// parallel attempts each hold a token while they run.
func (l *Limiter) Refund(key string) {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	b := l.get(key)
	b.tokens = math.Min(l.burst, b.tokens+1)
}

// get returns key's bucket, refilled to now, creating it (and evicting the
// least recently used bucket if full) as needed. Caller holds l.mu.
func (l *Limiter) get(key string) *bucket {
	now := l.now()
	if el, ok := l.buckets[key]; ok {
		l.lru.MoveToFront(el)
		b := el.Value.(*bucket)
		if elapsed := now.Sub(b.last).Seconds(); elapsed > 0 {
			b.tokens = math.Min(l.burst, b.tokens+elapsed*l.rate)
		}
		b.last = now
		return b
	}
	if l.lru.Len() >= l.maxKeys {
		oldest := l.lru.Back()
		l.lru.Remove(oldest)
		delete(l.buckets, oldest.Value.(*bucket).key)
		l.evicted++
	}
	b := &bucket{key: key, tokens: l.burst, last: now}
	l.buckets[key] = l.lru.PushFront(b)
	return b
}

// Len is the number of buckets held.
func (l *Limiter) Len() int {
	if l == nil {
		return 0
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.lru.Len()
}

// Evicted is how many buckets were dropped to stay within MaxKeys. A rising
// count means more distinct clients than MaxKeys are active.
func (l *Limiter) Evicted() uint64 {
	if l == nil {
		return 0
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.evicted
}

// RetryAfterSeconds rounds a wait up to whole seconds for the Retry-After
// header (at least 1).
func RetryAfterSeconds(d time.Duration) int {
	s := int(math.Ceil(d.Seconds()))
	if s < 1 {
		return 1
	}
	return s
}
