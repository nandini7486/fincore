package auth

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/nandini7486/fincore/backend/internal/audit"
	"github.com/nandini7486/fincore/backend/internal/platform/db"
	"github.com/nandini7486/fincore/backend/internal/platform/httpx"
	"github.com/nandini7486/fincore/backend/internal/ratelimit"
)

// Options configures Middleware. The zero value means no failure limit.
type Options struct {
	// FailureLimit caps authentication failures per client IP. Beyond it a
	// failure is answered 429 and is NOT audited: otherwise anyone could
	// grow the append-only audit log without limit by sending bad tokens.
	// Requests with a valid token are never refused here, so users behind a
	// shared IP are not locked out by one misbehaving client.
	FailureLimit *ratelimit.Limiter
	// OnLimited is called when a failure is refused (metrics).
	OnLimited func(r *http.Request)
	// Signer verifies JWT access tokens. Nil means only API tokens work.
	Signer *Signer
}

// Authenticate resolves a bearer token to its user. API tokens carry a
// prefix; anything else is tried as a JWT access token. Both fail the same
// way (ErrUnknownToken), including expired and revoked tokens. Long-lived
// requests (the notification stream) call it again to notice revocation.
func Authenticate(ctx context.Context, q db.DBTX, s *Signer, token string) (Identity, error) {
	if strings.HasPrefix(token, tokenPrefix) {
		return LookupByToken(ctx, q, token)
	}
	return LookupByAccessToken(ctx, q, s, token)
}

// BearerToken returns the token from an Authorization header value.
func BearerToken(header string) (string, bool) { return bearerToken(header) }

// Middleware authenticates the bearer token and stores the Identity in the
// request context. Failures return 401 and are audited (best effort).
func Middleware(q db.DBTX, opts Options) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			token, ok := bearerToken(r.Header.Get("Authorization"))
			if !ok {
				unauthenticated(w, r, q, opts, "missing_token")
				return
			}
			id, err := Authenticate(r.Context(), q, opts.Signer, token)
			if errors.Is(err, ErrUnknownToken) {
				unauthenticated(w, r, q, opts, "invalid_token")
				return
			}
			if err != nil {
				httpx.WriteInternalError(w, r, err)
				return
			}
			next.ServeHTTP(w, r.WithContext(WithIdentity(r.Context(), id)))
		})
	}
}

func unauthenticated(w http.ResponseWriter, r *http.Request, q db.DBTX, opts Options, reason string) {
	if ok, wait := opts.FailureLimit.Allow(httpx.ClientKey(r)); !ok {
		if opts.OnLimited != nil {
			opts.OnLimited(r)
		}
		w.Header().Set("Retry-After", strconv.Itoa(ratelimit.RetryAfterSeconds(wait)))
		httpx.WriteError(w, r, http.StatusTooManyRequests, "RATE_LIMITED",
			"Too many failed authentication attempts. Retry later.")
		return
	}
	audit.WriteBestEffort(r.Context(), q, audit.Entry{
		Action:    "auth.failure",
		Outcome:   audit.Failure,
		IPAddress: httpx.ClientIP(r),
		Details:   map[string]any{"reason": reason, "method": r.Method, "path": r.URL.Path},
	})
	w.Header().Set("WWW-Authenticate", `Bearer realm="fincore"`)
	httpx.WriteError(w, r, http.StatusUnauthorized, "UNAUTHENTICATED", "Missing or invalid bearer token.")
}

// RequireRole allows only callers with the given role. Others get 403 and
// an authz.denied audit record. Must run after Middleware.
func RequireRole(q db.DBTX, role Role) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			id, ok := FromContext(r.Context())
			if !ok {
				httpx.WriteInternalError(w, r, errors.New("RequireRole used without auth.Middleware"))
				return
			}
			if id.Role != role {
				actor := id.UserID
				audit.WriteBestEffort(r.Context(), q, audit.Entry{
					ActorUserID: &actor,
					Action:      "authz.denied",
					Outcome:     audit.Denied,
					IPAddress:   httpx.ClientIP(r),
					Details:     map[string]any{"required_role": string(role), "method": r.Method, "path": r.URL.Path},
				})
				httpx.WriteError(w, r, http.StatusForbidden, "FORBIDDEN", "You do not have permission to perform this action.")
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}
