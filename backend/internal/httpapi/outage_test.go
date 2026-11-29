package httpapi_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/nandini7486/fincore/backend/internal/httpapi"
)

// With the database unreachable, the API answers fast and honestly: liveness
// stays up, readiness and every database-backed route return 503 with
// Retry-After, and nothing hangs or panics.
func TestDatabaseUnreachable(t *testing.T) {
	pool, err := pgxpool.New(context.Background(), "postgres://x:y@127.0.0.1:1/db?connect_timeout=2&sslmode=disable")
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	h := httpapi.NewRouter(httpapi.Deps{DB: pool})

	for _, tc := range []struct {
		method, path string
		auth         bool
		status       int
	}{
		{http.MethodGet, "/healthz", false, 200},
		{http.MethodGet, "/readyz", false, 503},
		{http.MethodGet, "/api/v1/me", true, 503},
		{http.MethodGet, "/api/v1/accounts/00000000-0000-4000-8000-000000000001", true, 503},
		{http.MethodPost, "/api/v1/payments", true, 503},
		{http.MethodGet, "/api/v1/notifications", true, 503},
	} {
		t.Run(tc.method+" "+tc.path, func(t *testing.T) {
			req := httptest.NewRequest(tc.method, tc.path, nil)
			if tc.auth {
				req.Header.Set("Authorization", "Bearer fct_0000000000000000000000000000000000000000000")
			}
			rec := httptest.NewRecorder()
			start := time.Now()
			h.ServeHTTP(rec, req)
			if d := time.Since(start); d > 3*time.Second {
				t.Fatalf("took %v; must fail fast", d)
			}
			if rec.Code != tc.status {
				t.Fatalf("status %d, want %d: %s", rec.Code, tc.status, rec.Body)
			}
			if tc.status == 503 && tc.path != "/readyz" {
				if rec.Header().Get("Retry-After") == "" || decodeError(t, rec).Code != "DATABASE_UNAVAILABLE" {
					t.Fatalf("want DATABASE_UNAVAILABLE with Retry-After: %v %s", rec.Header(), rec.Body)
				}
			}
		})
	}
}
