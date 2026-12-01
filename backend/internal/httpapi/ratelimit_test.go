package httpapi_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/nandini7486/fincore/backend/internal/httpapi"
	"github.com/nandini7486/fincore/backend/internal/platform/metrics"
	"github.com/nandini7486/fincore/backend/internal/ratelimit"
)

type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *fakeClock) now() time.Time      { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *fakeClock) add(d time.Duration) { c.mu.Lock(); c.t = c.t.Add(d); c.mu.Unlock() }

// limitedEnv is a moneyEnv whose router has the given limits and a fake clock.
func limitedEnv(t *testing.T, mk func(now func() time.Time) httpapi.Limits) (*moneyEnv, *fakeClock, *prometheus.Registry) {
	t.Helper()
	m := setupMoney(t) // users and accounts created through the unlimited router
	c := &fakeClock{t: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}
	reg := prometheus.NewRegistry()
	m.handler = httpapi.NewRouter(httpapi.Deps{DB: m.db.App, Metrics: metrics.NewHTTP(reg), Limits: mk(c.now)})
	return m, c, reg
}

func (m *moneyEnv) from(t *testing.T, ip, method, path, token, key, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.RemoteAddr = ip + ":40000"
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if key != "" {
		req.Header.Set("Idempotency-Key", key)
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	rec := httptest.NewRecorder()
	m.handler.ServeHTTP(rec, req)
	return rec
}

func limited(t *testing.T, rec *httptest.ResponseRecorder) {
	t.Helper()
	if rec.Code != http.StatusTooManyRequests || rec.Header().Get("Retry-After") == "" {
		t.Fatalf("got %d Retry-After=%q, want 429 with Retry-After: %s", rec.Code, rec.Header().Get("Retry-After"), rec.Body)
	}
	if code := decodeError(t, rec).Code; code != "RATE_LIMITED" {
		t.Fatalf("code %s, want RATE_LIMITED", code)
	}
}

// Closes the V1 known limitation: bad tokens can no longer grow the
// append-only audit log without limit.
func TestAuthFailuresAreLimitedPerIPWithoutAuditing(t *testing.T) {
	m, clk, reg := limitedEnv(t, func(now func() time.Time) httpapi.Limits {
		return httpapi.Limits{AuthFailures: ratelimit.New(1.0/60, 3, 100).WithClock(now)} // 1/min, burst 3
	})
	auditRows := func() int { return m.count(t, `SELECT count(*) FROM audit_log WHERE action = 'auth.failure'`) }
	start := auditRows()

	// Missing and invalid tokens both count as failures.
	for _, tok := range []string{"", "fct_bad1", "fct_bad2"} {
		if rec := m.from(t, "203.0.113.7", http.MethodGet, "/api/v1/me", tok, "", ""); rec.Code != http.StatusUnauthorized {
			t.Fatalf("failure within the limit = %d, want 401", rec.Code)
		}
	}
	for i := 0; i < 50; i++ {
		limited(t, m.from(t, "203.0.113.7", http.MethodGet, "/api/v1/me", "fct_bad", "", ""))
	}
	if got := auditRows() - start; got != 3 {
		t.Fatalf("53 failures wrote %d audit rows, want 3 (the rest refused unaudited)", got)
	}

	t.Run("a valid token from the same IP still works", func(t *testing.T) {
		if rec := m.from(t, "203.0.113.7", http.MethodGet, "/api/v1/me", m.aliceToken, "", ""); rec.Code != http.StatusOK {
			t.Fatalf("valid token from a limited IP = %d, want 200", rec.Code)
		}
	})
	t.Run("other IPs are unaffected", func(t *testing.T) {
		if rec := m.from(t, "198.51.100.9", http.MethodGet, "/api/v1/me", "fct_bad", "", ""); rec.Code != http.StatusUnauthorized {
			t.Fatalf("other IP = %d, want 401", rec.Code)
		}
	})
	t.Run("the limit refills", func(t *testing.T) {
		clk.add(61 * time.Second)
		if rec := m.from(t, "203.0.113.7", http.MethodGet, "/api/v1/me", "fct_bad", "", ""); rec.Code != http.StatusUnauthorized {
			t.Fatalf("after refill = %d, want 401", rec.Code)
		}
		limited(t, m.from(t, "203.0.113.7", http.MethodGet, "/api/v1/me", "fct_bad", "", ""))
	})
	if v := rateLimited(t, reg, "auth_failure"); v != 51 {
		t.Fatalf("fincore_rate_limited_total{limit=auth_failure} = %v, want 51", v)
	}
}

// One IPv6 client usually holds a whole /64. Bad tokens from many addresses
// in it share one failure bucket; another /64 has its own.
func TestAuthFailureLimitKeysIPv6On64(t *testing.T) {
	m, _, _ := limitedEnv(t, func(now func() time.Time) httpapi.Limits {
		return httpapi.Limits{AuthFailures: ratelimit.New(1.0/60, 1, 100).WithClock(now)} // burst 1
	})
	if rec := m.from(t, "[2001:db8:0:1::1]", http.MethodGet, "/api/v1/me", "fct_bad", "", ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("first failure = %d, want 401", rec.Code)
	}
	for i := 2; i <= 20; i++ {
		limited(t, m.from(t, fmt.Sprintf("[2001:db8:0:1::%x]", i), http.MethodGet, "/api/v1/me", "fct_bad", "", ""))
	}
	if rec := m.from(t, "[2001:db8:0:2::1]", http.MethodGet, "/api/v1/me", "fct_bad", "", ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("another /64 = %d, want 401", rec.Code)
	}
}

func TestPerUserLimit(t *testing.T) {
	m, clk, reg := limitedEnv(t, func(now func() time.Time) httpapi.Limits {
		return httpapi.Limits{PerUser: ratelimit.New(1, 5, 100).WithClock(now)} // 1/s, burst 5
	})
	auditBefore := m.count(t, `SELECT count(*) FROM audit_log`)
	for i := 0; i < 5; i++ {
		if rec := m.from(t, "203.0.113.1", http.MethodGet, "/api/v1/me", m.aliceToken, "", ""); rec.Code != http.StatusOK {
			t.Fatalf("request %d = %d", i+1, rec.Code)
		}
	}
	rec := m.from(t, "203.0.113.1", http.MethodGet, "/api/v1/me", m.aliceToken, "", "")
	limited(t, rec)
	if rec.Header().Get("Retry-After") != "1" {
		t.Fatalf("Retry-After = %q, want 1", rec.Header().Get("Retry-After"))
	}
	// Per user, not per IP: bob on the same IP is unaffected.
	if rec := m.from(t, "203.0.113.1", http.MethodGet, "/api/v1/me", m.bobToken, "", ""); rec.Code != http.StatusOK {
		t.Fatalf("bob = %d, want 200", rec.Code)
	}
	// Changing IP does not reset alice's limit.
	limited(t, m.from(t, "198.51.100.2", http.MethodGet, "/api/v1/me", m.aliceToken, "", ""))
	if got := m.count(t, `SELECT count(*) FROM audit_log`); got != auditBefore {
		t.Fatalf("refused requests wrote %d audit rows", got-auditBefore)
	}
	clk.add(time.Second)
	if rec := m.from(t, "203.0.113.1", http.MethodGet, "/api/v1/me", m.aliceToken, "", ""); rec.Code != http.StatusOK {
		t.Fatalf("after refill = %d", rec.Code)
	}
	if v := rateLimited(t, reg, "user"); v != 2 {
		t.Fatalf("user limit counter = %v, want 2", v)
	}
}

// A refused payment does nothing and does not burn its Idempotency-Key.
func TestMoneyWriteLimitDoesNotBurnTheKey(t *testing.T) {
	m, clk, _ := limitedEnv(t, func(now func() time.Time) httpapi.Limits {
		return httpapi.Limits{MoneyWrites: ratelimit.New(1, 2, 100).WithClock(now)}
	})
	m.topUp(t, m.adminToken, m.aliceAcct, "100.00") // the admin's own bucket
	for i := 0; i < 2; i++ {
		if rec := m.from(t, "203.0.113.1", http.MethodPost, "/api/v1/payments", m.aliceToken, newKey(), payBody(m.aliceAcct, m.bobAcct, "1.00")); rec.Code != http.StatusCreated {
			t.Fatalf("payment %d = %d %s", i+1, rec.Code, rec.Body)
		}
	}
	key := newKey()
	before := m.snap(t)
	limited(t, m.from(t, "203.0.113.1", http.MethodPost, "/api/v1/payments", m.aliceToken, key, payBody(m.aliceAcct, m.bobAcct, "5.00")))
	if after := m.snap(t); after != before {
		t.Fatalf("a refused payment wrote something: %+v -> %+v", before, after)
	}
	if n := m.count(t, `SELECT count(*) FROM idempotency_records WHERE key = $1`, key); n != 0 {
		t.Fatalf("the refused payment claimed its key (%d records)", n)
	}
	// Reads are not money writes.
	if rec := m.from(t, "203.0.113.1", http.MethodGet, "/api/v1/accounts/"+m.aliceAcct, m.aliceToken, "", ""); rec.Code != http.StatusOK {
		t.Fatalf("read while money-limited = %d", rec.Code)
	}
	clk.add(time.Second)
	for i := 0; i < 2; i++ { // the retry, then a duplicate of it
		rec := m.from(t, "203.0.113.1", http.MethodPost, "/api/v1/payments", m.aliceToken, key, payBody(m.aliceAcct, m.bobAcct, "5.00"))
		if rec.Code != http.StatusCreated {
			t.Fatalf("retry %d with the same key = %d %s", i+1, rec.Code, rec.Body)
		}
		clk.add(time.Second)
	}
	if got := m.balance(t, m.aliceToken, m.aliceAcct); got != "93.00" {
		t.Fatalf("alice = %s, want 93.00 (100 - 1 - 1 - 5 once)", got)
	}
}

func TestTopUpsShareTheMoneyLimit(t *testing.T) {
	m, _, _ := limitedEnv(t, func(now func() time.Time) httpapi.Limits {
		return httpapi.Limits{MoneyWrites: ratelimit.New(1, 1, 100).WithClock(now)}
	})
	if rec := m.from(t, "203.0.113.1", http.MethodPost, "/api/v1/accounts/"+m.aliceAcct+"/topups", m.adminToken, newKey(), topUpBody("1.00")); rec.Code != http.StatusCreated {
		t.Fatalf("first top-up = %d", rec.Code)
	}
	limited(t, m.from(t, "203.0.113.1", http.MethodPost, "/api/v1/accounts/"+m.aliceAcct+"/topups", m.adminToken, newKey(), topUpBody("1.00")))
	// A non-admin is refused by role before the money limit is consulted.
	if rec := m.from(t, "203.0.113.1", http.MethodPost, "/api/v1/accounts/"+m.aliceAcct+"/topups", m.aliceToken, newKey(), topUpBody("1.00")); rec.Code != http.StatusForbidden {
		t.Fatalf("non-admin top-up = %d, want 403", rec.Code)
	}
}

// With every limit enabled, every registered route still requires a token
// (the limiters must not create a bypass).
func TestLimitsDoNotBypassAuthentication(t *testing.T) {
	m, _, _ := limitedEnv(t, func(now func() time.Time) httpapi.Limits {
		return httpapi.Limits{
			AuthFailures: ratelimit.New(100, 1000, 100).WithClock(now),
			PerUser:      ratelimit.New(100, 1000, 100).WithClock(now),
			MoneyWrites:  ratelimit.New(100, 1000, 100).WithClock(now),
		}
	})
	for _, rt := range allRoutes(t, m.handler) {
		if publicRoutes[rt.method+" "+rt.pattern] {
			continue
		}
		path := strings.NewReplacer("{accountID}", m.aliceAcct, "{paymentID}", m.aliceAcct).Replace(rt.pattern)
		if rec := m.from(t, "203.0.113.5", rt.method, path, "", "", ""); rec.Code != http.StatusUnauthorized {
			t.Errorf("%s %s without a token = %d, want 401", rt.method, path, rec.Code)
		}
	}
}

// rateLimited returns fincore_rate_limited_total for one limit label.
func rateLimited(t *testing.T, reg *prometheus.Registry, limit string) float64 {
	t.Helper()
	mfs, err := reg.Gather()
	if err != nil {
		t.Fatal(err)
	}
	for _, mf := range mfs {
		if mf.GetName() != "fincore_rate_limited_total" {
			continue
		}
		for _, m := range mf.GetMetric() {
			for _, l := range m.GetLabel() {
				if l.GetName() == "limit" && l.GetValue() == limit {
					return m.GetCounter().GetValue()
				}
			}
		}
	}
	return 0
}
