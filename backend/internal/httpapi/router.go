// Package httpapi wires FinCore's HTTP routes, middleware and handlers.
package httpapi

import (
	"context"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/nandini7486/fincore/backend/internal/auth"
	"github.com/nandini7486/fincore/backend/internal/platform/db"
	"github.com/nandini7486/fincore/backend/internal/platform/httpx"
	"github.com/nandini7486/fincore/backend/internal/platform/metrics"
	"github.com/nandini7486/fincore/backend/internal/webhooks"
)

// Pool is the subset of *pgxpool.Pool the API needs.
type Pool interface {
	db.Pool
	Ping(ctx context.Context) error
}

type Deps struct {
	DB Pool
	// Metrics, if set, records request counts and latency. /metrics itself
	// is served on a separate internal listener, not by this router.
	Metrics *metrics.HTTP
	// Limits are the rate limiters; the zero value disables them.
	Limits Limits
	// Stream configures GET /api/v1/notifications/stream; the zero value
	// disables it.
	Stream StreamConfig
	// Signer issues and verifies JWT access tokens. Nil disables password
	// login (API tokens still work).
	Signer *auth.Signer
	// WebhookDevHosts may be registered with http and private addresses
	// (local test receivers only, ADR 0016).
	WebhookDevHosts webhooks.DevHosts
}

// NewRouter builds the HTTP handler.
//
// Middleware order: requestID first so every log line and error carries
// it; accessLog outside recoverer so panics are logged with status 500.
func NewRouter(d Deps) http.Handler {
	r := chi.NewRouter()
	r.Use(requestID)
	if d.Metrics != nil {
		r.Use(d.Metrics.Middleware)
	}
	r.Use(accessLog, recoverer, secureHeaders)

	r.NotFound(func(w http.ResponseWriter, r *http.Request) {
		httpx.WriteError(w, r, http.StatusNotFound, "NOT_FOUND", "Resource not found.")
	})
	r.MethodNotAllowed(func(w http.ResponseWriter, r *http.Request) {
		httpx.WriteError(w, r, http.StatusMethodNotAllowed, "METHOD_NOT_ALLOWED", "Method not allowed.")
	})

	r.Get("/healthz", healthz)
	r.Get("/readyz", readyz(d.DB))

	r.Route("/api/v1", func(r chi.Router) {
		r.Use(requireJSON)
		a := authDeps{db: d.DB, signer: d.Signer, failures: d.Limits.AuthFailures, account: d.Limits.LoginPerAccount, loginIP: d.Limits.LoginPerIP, metrics: d.Metrics}

		// Public: obtaining and ending sessions. Failures share the per-IP
		// failure limit with bad bearer tokens (ADR 0006, ADR 0007).
		r.Post("/auth/login", a.login)
		r.Post("/auth/refresh", a.refresh)
		r.Post("/auth/logout", a.logout)

		// Everything else requires a bearer token (API token or access token).
		r.Group(func(r chi.Router) {
			r.Use(auth.Middleware(d.DB, auth.Options{
				FailureLimit: d.Limits.AuthFailures,
				OnLimited:    func(*http.Request) { d.Metrics.RateLimited("auth_failure") }, // nil-safe: no-op without metrics
				Signer:       d.Signer,
			}))
			r.Use(limitUser(d.Limits.PerUser, "user", d.Metrics))
			money := limitUser(d.Limits.MoneyWrites, "money_write", d.Metrics)
			r.Get("/me", me)
			r.Post("/auth/logout-all", a.logoutAll)
			r.Post("/me/password", a.changePassword)
			r.Get("/me/preferences", getPreferences(d.DB))
			r.Put("/me/preferences", putPreferences(d.DB))
			r.Get("/accounts", listAccounts(d.DB))
			r.Post("/accounts", createAccount(d.DB))
			r.Get("/accounts/{accountID}", getAccount(d.DB))
			r.With(auth.RequireRole(d.DB, auth.RoleAdmin), money).
				Post("/accounts/{accountID}/topups", createTopUp(d.DB))
			r.With(money).Post("/payments", createPayment(d.DB))
			r.Get("/payments/{paymentID}", getPayment(d.DB))
			r.Get("/accounts/{accountID}/payments", accountPayments(d.DB))
			r.Get("/notifications", listNotifications(d.DB))
			r.Get("/notifications/stream", streamNotifications(d.DB, d.Signer, d.Stream, d.Metrics))
			r.Get("/webhooks", listWebhooks(d.DB))
			r.Post("/webhooks", createWebhook(d.DB, d.WebhookDevHosts))
			r.Delete("/webhooks/{webhookID}", deleteWebhook(d.DB))
			r.Get("/webhooks/{webhookID}/deliveries", listWebhookDeliveries(d.DB))
			r.Post("/webhooks/{webhookID}/deliveries/{deliveryID}/retry", retryWebhookDelivery(d.DB))
			r.Post("/webhooks/{webhookID}/rotate-secret", rotateWebhookSecret(d.DB))
		})
	})

	return r
}

func healthz(w http.ResponseWriter, _ *http.Request) {
	httpx.WriteJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func readyz(p Pool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		defer cancel()
		if err := p.Ping(ctx); err != nil {
			httpx.WriteError(w, r, http.StatusServiceUnavailable, "NOT_READY", "Database is not reachable.")
			return
		}
		httpx.WriteJSON(w, http.StatusOK, map[string]string{"status": "ready"})
	}
}

type meResponse struct {
	UserID     string `json:"user_id"`
	Name       string `json:"name"`
	Email      string `json:"email"`
	Role       string `json:"role"`
	AuthMethod string `json:"auth_method"`
}

// me returns the authenticated caller. Useful to verify a token.
func me(w http.ResponseWriter, r *http.Request) {
	id, _ := auth.FromContext(r.Context())
	httpx.WriteJSON(w, http.StatusOK, meResponse{
		UserID: id.UserID, Name: id.Name, Email: id.Email, Role: string(id.Role), AuthMethod: string(id.AuthMethod),
	})
}
