package httpapi

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// These tests need no database: /healthz and middleware never touch it.

func TestValidRequestID(t *testing.T) {
	valid := []string{"a", "req_123", "client-abc.123", strings.Repeat("x", 128)}
	invalid := []string{"", "has space", "new\nline", "quote\"", strings.Repeat("x", 129), "émoji"}
	for _, id := range valid {
		if !validRequestID(id) {
			t.Errorf("validRequestID(%q) = false, want true", id)
		}
	}
	for _, id := range invalid {
		if validRequestID(id) {
			t.Errorf("validRequestID(%q) = true, want false", id)
		}
	}
}

func TestHealthzWithoutDatabase(t *testing.T) {
	h := NewRouter(Deps{})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if rec.Code != http.StatusOK || rec.Body.String() != "{\"status\":\"ok\"}\n" {
		t.Fatalf("healthz = %d %q", rec.Code, rec.Body.String())
	}
	if !strings.HasPrefix(rec.Header().Get("X-Request-ID"), "req_") {
		t.Fatal("missing generated X-Request-ID")
	}
}

func TestRecovererReturns500(t *testing.T) {
	h := requestID(recoverer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		panic("boom")
	})))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d", rec.Code)
	}
	if strings.Contains(rec.Body.String(), "boom") {
		t.Fatal("panic value leaked to client")
	}
}

// A panic after part of the response was sent must not append an error body
// to it: the connection is aborted instead (net/http drops it quietly).
func TestRecovererAbortsAfterAPartialResponse(t *testing.T) {
	h := recoverer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"partial":`))
		panic("boom")
	}))
	rec := httptest.NewRecorder()
	defer func() {
		if r := recover(); r != http.ErrAbortHandler {
			t.Fatalf("recovered %v, want http.ErrAbortHandler", r)
		}
		if strings.Contains(rec.Body.String(), "INTERNAL") {
			t.Fatalf("error body appended to a partial response: %q", rec.Body.String())
		}
	}()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	t.Fatal("handler returned normally")
}

func TestEveryResponseIsNotCacheableOrSniffable(t *testing.T) {
	h := NewRouter(Deps{})
	for _, path := range []string{"/healthz", "/nope", "/api/v1/me"} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Header().Get("Cache-Control") != "no-store" || rec.Header().Get("X-Content-Type-Options") != "nosniff" {
			t.Errorf("%s: Cache-Control=%q X-Content-Type-Options=%q", path, rec.Header().Get("Cache-Control"), rec.Header().Get("X-Content-Type-Options"))
		}
	}
}
