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

// VAPT finding 2: a JSON body must say it is JSON. A cross-site HTML form can
// send text/plain or form-encoded bodies without a CORS preflight; refusing
// them closes that door before any handler (login included) reads the body.
func TestBodiesMustBeJSON(t *testing.T) {
	h := NewRouter(Deps{}) // no signer: a request that gets through answers 503
	send := func(contentType, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", strings.NewReader(body))
		if contentType != "" {
			req.Header.Set("Content-Type", contentType)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}
	body := `{"email":"a@b.c","password":"pw"}`
	for _, ct := range []string{"", "text/plain", "text/plain; charset=utf-8", "application/x-www-form-urlencoded",
		"multipart/form-data; boundary=x", "application/jsonp", "application/json-patch+json", "json", ";;;"} {
		if rec := send(ct, body); rec.Code != http.StatusUnsupportedMediaType || !strings.Contains(rec.Body.String(), "UNSUPPORTED_MEDIA_TYPE") {
			t.Errorf("Content-Type %q = %d %s, want 415", ct, rec.Code, rec.Body)
		}
	}
	for _, ct := range []string{"application/json", "application/json; charset=utf-8", "Application/JSON"} {
		if rec := send(ct, body); rec.Code != http.StatusServiceUnavailable {
			t.Errorf("Content-Type %q = %d, want to reach the handler (503 here)", ct, rec.Code)
		}
	}
	// A POST without a body (open an account, logout-all) needs no type.
	if rec := send("", ""); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("a body-less POST = %d, want to reach the handler (503 here)", rec.Code)
	}
}

// VAPT finding 6: API responses cannot be framed or run as a page.
func TestAPIResponsesForbidFramingAndContent(t *testing.T) {
	h := NewRouter(Deps{})
	for _, path := range []string{"/healthz", "/api/v1/nope"} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if got := rec.Header().Get("Content-Security-Policy"); got != "default-src 'none'; frame-ancestors 'none'" {
			t.Errorf("%s: Content-Security-Policy %q", path, got)
		}
	}
}
