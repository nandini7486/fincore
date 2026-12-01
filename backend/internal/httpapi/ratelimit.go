package httpapi

import (
	"net/http"
	"strconv"

	"github.com/nandini7486/fincore/backend/internal/auth"
	"github.com/nandini7486/fincore/backend/internal/platform/httpx"
	"github.com/nandini7486/fincore/backend/internal/platform/metrics"
	"github.com/nandini7486/fincore/backend/internal/ratelimit"
)

// Limits are the API's rate limiters (ADR 0006). A nil limiter means no limit.
type Limits struct {
	// AuthFailures: failed authentications per client IP. Over the limit,
	// failures get 429 and are not audited.
	AuthFailures *ratelimit.Limiter
	// PerUser: all authenticated requests per user.
	PerUser *ratelimit.Limiter
	// MoneyWrites: payments and top-ups per user (tighter).
	MoneyWrites *ratelimit.Limiter
	// LoginPerAccount: password attempts per account (normalized email),
	// from any IP: stops password spraying across many addresses. A correct
	// password refunds its attempt (ADR 0008).
	LoginPerAccount *ratelimit.Limiter
	// LoginPerIP: password attempts (login and password change) per client,
	// whatever the outcome, checked BEFORE the slow password hash. Without
	// it one client could keep every hashing slot busy and queue everyone
	// else's login. It is generous (no person types 30 passwords a minute),
	// and is the one limit that can refuse a correct password from a busy
	// shared address (ADR 0008).
	LoginPerIP *ratelimit.Limiter
}

// limitUser refuses an authenticated user's request once their bucket is
// empty. It runs before the handler, so a refused payment never claims its
// Idempotency-Key and can be retried with the same key. Refusals are not
// audited (the point is to bound the cost of abuse); they are counted.
func limitUser(l *ratelimit.Limiter, name string, m *metrics.HTTP) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		if l == nil {
			return next
		}
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			id, _ := auth.FromContext(r.Context())
			if ok, wait := l.Allow(id.UserID); !ok {
				m.RateLimited(name)
				w.Header().Set("Retry-After", strconv.Itoa(ratelimit.RetryAfterSeconds(wait)))
				httpx.WriteError(w, r, http.StatusTooManyRequests, "RATE_LIMITED",
					"Too many requests. Nothing was done; retry later (with the same Idempotency-Key for payments).")
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}
