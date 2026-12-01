package httpx_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/netip"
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

func TestClientKey(t *testing.T) {
	cases := map[string]string{
		"203.0.113.7:5000":                       "203.0.113.7",
		"[2001:db8:1:2::1]:443":                  "2001:db8:1:2::/64",
		"[2001:db8:1:2:ffff:ffff:ffff:ffff]:443": "2001:db8:1:2::/64", // same /64, same bucket
		"[2001:db8:1:3::1]:443":                  "2001:db8:1:3::/64",
		"[::ffff:203.0.113.7]:5000":              "203.0.113.7", // IPv4-mapped
		"not-an-address":                         "",
	}
	for remote, want := range cases {
		r := httptest.NewRequest("GET", "/", nil)
		r.RemoteAddr = remote
		if got := httpx.ClientKey(r); got != want {
			t.Errorf("ClientKey(%q) = %q, want %q", remote, got, want)
		}
	}
}

func TestClientIPTrustsXRealIPOnlyFromTrustedProxies(t *testing.T) {
	httpx.SetTrustedProxies([]netip.Prefix{netip.MustParsePrefix("172.18.0.0/16")})
	t.Cleanup(func() { httpx.SetTrustedProxies(nil) })
	for _, tc := range []struct{ peer, realIP, want string }{
		{"172.18.0.5:5000", "203.0.113.9", "203.0.113.9"},          // from the proxy: believed
		{"172.18.0.5:5000", "", "172.18.0.5"},                      // proxy sent none: the proxy itself
		{"172.18.0.5:5000", "not an ip", "172.18.0.5"},             // garbage ignored
		{"172.18.0.5:5000", "2001:db8::1", "2001:db8::1"},          // IPv6 client
		{"198.51.100.7:5000", "203.0.113.9", "198.51.100.7"},       // anyone else: header ignored
		{"[::ffff:172.18.0.5]:5000", "203.0.113.9", "203.0.113.9"}, // IPv4-mapped proxy address
	} {
		r := httptest.NewRequest("GET", "/", nil)
		r.RemoteAddr = tc.peer
		if tc.realIP != "" {
			r.Header.Set("X-Real-IP", tc.realIP)
		}
		r.Header.Set("X-Forwarded-For", "10.0.0.1") // never used
		if got := httpx.ClientIP(r); got != tc.want {
			t.Errorf("peer %s, X-Real-IP %q: ClientIP = %q, want %q", tc.peer, tc.realIP, got, tc.want)
		}
	}
}
