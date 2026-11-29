package auth

import (
	"context"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestHashAndVerify(t *testing.T) {
	ctx := context.Background()
	h, err := HashPassword(ctx, "correct horse battery")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(h, "$argon2id$v=19$m=19456,t=2,p=1$") {
		t.Fatalf("hash = %s", h)
	}
	for pw, want := range map[string]bool{
		"correct horse battery":     true,
		"correct horse batterY":     false,
		"correct horse battery ":    false,
		"":                          false,
		strings.Repeat("a", 10_000): false, // longer than the max: never hashed
	} {
		if ok, err := VerifyPassword(ctx, pw, h); err != nil || ok != want {
			t.Errorf("VerifyPassword(%.20q) = %v, %v; want %v", pw, ok, err, want)
		}
	}
	// Salted: the same password hashes differently each time.
	h2, _ := HashPassword(ctx, "correct horse battery")
	if h2 == h {
		t.Fatal("two hashes of one password are identical: no salt")
	}
}

func TestPasswordPolicy(t *testing.T) {
	for pw, ok := range map[string]bool{
		strings.Repeat("a", 11):  false,
		strings.Repeat("a", 12):  true,
		strings.Repeat("a", 256): true,
		strings.Repeat("a", 257): false,
		"bad utf-8 \xff\xfe xx":  false,
		"pässwörd-ünïcode":       true,
	} {
		if err := CheckPasswordPolicy(pw); (err == nil) != ok {
			t.Errorf("policy(%.20q) err=%v, want ok=%v", pw, err, ok)
		}
		if _, err := HashPassword(context.Background(), pw); (err == nil) != ok {
			t.Errorf("HashPassword(%.20q) err=%v, want ok=%v", pw, err, ok)
		}
	}
}

// A tampered or corrupt hash row must be an error, never a match, and never
// expensive. Parameters are set just past each bound (not to extreme values),
// so if a bound ever regresses this test fails in about a second instead of
// asking argon2 for gigabytes of memory.
func TestMalformedHashes(t *testing.T) {
	ctx := context.Background()
	good, _ := HashPassword(ctx, "correct horse battery")
	parts := strings.Split(good, "$")
	for name, h := range map[string]string{
		"empty":          "",
		"bcrypt":         "$2a$10$abcdefghijklmnopqrstuv",
		"argon2i":        strings.Replace(good, "argon2id", "argon2i", 1),
		"old version":    strings.Replace(good, "v=19", "v=16", 1),
		"huge memory":    strings.Replace(good, "m=19456", "m=262145", 1),
		"huge time":      strings.Replace(good, "t=2", "t=11", 1),
		"zero time":      strings.Replace(good, "t=2", "t=0", 1),
		"many lanes":     strings.Replace(good, "p=1", "p=17", 1),
		"no salt":        "$" + strings.Join([]string{parts[1], parts[2], parts[3], "", parts[5]}, "$"),
		"short key":      "$" + strings.Join([]string{parts[1], parts[2], parts[3], parts[4], "AAAA"}, "$"),
		"bad base64":     "$" + strings.Join([]string{parts[1], parts[2], parts[3], "!!!!", parts[5]}, "$"),
		"extra field":    good + "$x",
		"params garbage": strings.Replace(good, "m=19456,t=2,p=1", "m=1;DROP", 1),
	} {
		t.Run(name, func(t *testing.T) {
			start := time.Now()
			ok, err := VerifyPassword(ctx, "correct horse battery", h)
			if ok || err == nil {
				t.Fatalf("malformed hash: ok=%v err=%v, want an error", ok, err)
			}
			if d := time.Since(start); d > 50*time.Millisecond {
				t.Fatalf("rejecting a malformed hash took %v", d)
			}
		})
	}
}

// At most 4 hashes run at once, however many logins arrive, and a waiter
// whose request is cancelled gives up instead of queueing forever.
func TestConcurrentHashingIsBounded(t *testing.T) {
	var running, peak atomic.Int32
	h, _ := HashPassword(context.Background(), "correct horse battery")
	var wg sync.WaitGroup
	for i := 0; i < 24; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			// Observe the semaphore's occupancy while verifying.
			done := make(chan struct{})
			go func() {
				for {
					select {
					case <-done:
						return
					default:
						n := int32(len(hashSlots))
						for {
							p := peak.Load()
							if n <= p || peak.CompareAndSwap(p, n) {
								break
							}
						}
						time.Sleep(time.Millisecond)
					}
				}
			}()
			running.Add(1)
			_, _ = VerifyPassword(context.Background(), "correct horse battery", h)
			running.Add(-1)
			close(done)
		}()
	}
	wg.Wait()
	if p := peak.Load(); p > 4 || p < 2 {
		t.Fatalf("peak concurrent hashes = %d, want between 2 and the cap of 4", p)
	}

	// Fill every slot, then a cancelled waiter must return promptly.
	for i := 0; i < cap(hashSlots); i++ {
		hashSlots <- struct{}{}
	}
	defer func() {
		for i := 0; i < cap(hashSlots); i++ {
			<-hashSlots
		}
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	start := time.Now()
	if _, err := VerifyPassword(ctx, "correct horse battery", h); err == nil {
		t.Fatal("verification ran although every slot was taken")
	}
	if d := time.Since(start); d > time.Second {
		t.Fatalf("cancelled waiter took %v to give up", d)
	}
}

// An unknown user costs the same as a wrong password (no email oracle).
func TestDummyHashCostsTheSame(t *testing.T) {
	ctx := context.Background()
	h, _ := HashPassword(ctx, "correct horse battery")
	burnDummyHash(ctx, "warm up") // first call builds the dummy
	measure := func(f func()) time.Duration {
		var best time.Duration = time.Hour
		for i := 0; i < 5; i++ {
			s := time.Now()
			f()
			if d := time.Since(s); d < best {
				best = d
			}
		}
		return best
	}
	real := measure(func() { _, _ = VerifyPassword(ctx, "wrong password!!", h) })
	dummy := measure(func() { burnDummyHash(ctx, "wrong password!!") })
	ratio := float64(dummy) / float64(real)
	if ratio < 0.7 || ratio > 1.4 {
		t.Fatalf("dummy verification %v vs real %v (ratio %.2f): timing reveals unknown users", dummy, real, ratio)
	}
}
