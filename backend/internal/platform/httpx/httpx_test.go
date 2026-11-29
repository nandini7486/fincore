package httpx_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/nandini7486/fincore/backend/internal/platform/httpx"
)

// realConnectError dials a closed port, so the error is exactly what pgx
// returns when the database is down.
func realConnectError(t *testing.T) error {
	t.Helper()
	_, err := pgconn.Connect(context.Background(), "postgres://x:y@127.0.0.1:1/db?connect_timeout=2&sslmode=disable")
	var ce *pgconn.ConnectError
	if !errors.As(err, &ce) {
		t.Fatalf("expected a *pgconn.ConnectError, got %T %v", err, err)
	}
	return err
}

func TestWriteInternalError(t *testing.T) {
	for _, tc := range []struct {
		name       string
		err        error
		cancel     bool
		status     int
		retryAfter string
		body       string
	}{
		{"unexpected error", errors.New("boom"), false, 500, "", "INTERNAL"},
		{"database unreachable", realConnectError(t), false, 503, "2", "DATABASE_UNAVAILABLE"},
		{"database unreachable, wrapped", fmt.Errorf("load account: %w", realConnectError(t)), false, 503, "2", "DATABASE_UNAVAILABLE"},
		{"client went away", errors.New("context canceled"), true, httpx.StatusClientClosedRequest, "", "CLIENT_CLOSED_REQUEST"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if tc.cancel {
				cancel()
			}
			req := httptest.NewRequest(http.MethodGet, "/x", nil).WithContext(ctx)
			rec := httptest.NewRecorder()
			httpx.WriteInternalError(rec, req, tc.err)
			if rec.Code != tc.status || rec.Header().Get("Retry-After") != tc.retryAfter {
				t.Fatalf("got %d Retry-After=%q, want %d %q", rec.Code, rec.Header().Get("Retry-After"), tc.status, tc.retryAfter)
			}
			if want := `"code":"` + tc.body + `"`; !contains(rec.Body.String(), want) {
				t.Fatalf("body %s missing %s", rec.Body, want)
			}
			if contains(rec.Body.String(), "127.0.0.1") || contains(rec.Body.String(), "boom") {
				t.Fatalf("internal detail leaked to the client: %s", rec.Body)
			}
		})
	}
}

func contains(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}
