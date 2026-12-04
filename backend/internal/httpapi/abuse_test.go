package httpapi_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nandini7486/fincore/backend/internal/httpapi"
	"github.com/nandini7486/fincore/backend/internal/ratelimit"
)

func (m *moneyEnv) loginFrom(t *testing.T, ip, email, pw string) *httptest.ResponseRecorder {
	t.Helper()
	return m.from(t, ip, http.MethodPost, "/api/v1/auth/login", "", "", fmt.Sprintf(`{"email":%q,"password":%q}`, email, pw))
}

func perAccount(burst int, now func() time.Time) httpapi.Limits {
	return httpapi.Limits{LoginPerAccount: ratelimit.New(1.0/60, burst, 1000).WithClock(now)}
}

// Password spraying: many IPs, one account. The per-IP limit never trips,
// the per-account one does.
func TestPasswordSprayingIsThrottledPerAccount(t *testing.T) {
	clk := &fakeClock{t: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}
	m, _ := sessionEnv(t, perAccount(5, clk.now))
	var codes []int
	for i := 0; i < 20; i++ {
		ip := fmt.Sprintf("198.51.100.%d", i+1) // a different IP every time
		codes = append(codes, m.loginFrom(t, ip, "alice@example.com", fmt.Sprintf("guess number %02d!!", i)).Code)
	}
	for i, c := range codes {
		want := http.StatusUnauthorized
		if i >= 5 {
			want = http.StatusTooManyRequests
		}
		if c != want {
			t.Fatalf("attempt %d from a fresh IP = %d, want %d (codes %v)", i+1, c, want, codes)
		}
	}
	// While throttled, even the correct password is refused: a success must
	// not be observable, or guessing could simply continue.
	if rec := m.loginFrom(t, "203.0.113.200", "alice@example.com", alicePassword); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("correct password while throttled = %d, want 429", rec.Code)
	}
	clk.add(61 * time.Second)
	if rec := m.loginFrom(t, "203.0.113.200", "alice@example.com", alicePassword); rec.Code != http.StatusOK {
		t.Fatalf("correct password after refill = %d", rec.Code)
	}
}

// Throttling must not reveal which emails exist: an unknown email is
// throttled exactly like a real one.
func TestThrottlingDoesNotRevealAccounts(t *testing.T) {
	m, _ := sessionEnv(t, perAccount(3, (&fakeClock{t: time.Unix(0, 0)}).now))
	seq := func(email string) []int {
		var c []int
		for i := 0; i < 6; i++ {
			c = append(c, m.loginFrom(t, "203.0.113.1", email, "wrong password number").Code)
		}
		return c
	}
	real, ghost := seq("alice@example.com"), seq("ghost@example.com")
	if fmt.Sprint(real) != fmt.Sprint(ghost) {
		t.Fatalf("real account %v vs unknown email %v: throttling reveals existence", real, ghost)
	}
}

func TestCorrectPasswordRefundsTheAttempt(t *testing.T) {
	m, _ := sessionEnv(t, perAccount(2, (&fakeClock{t: time.Unix(0, 0)}).now))
	for i := 0; i < 20; i++ {
		if rec := m.loginFrom(t, "203.0.113.1", "alice@example.com", alicePassword); rec.Code != http.StatusOK {
			t.Fatalf("successful login %d = %d: successes must not use up attempts", i+1, rec.Code)
		}
	}
}

// Case and whitespace variants of an email share one bucket.
func TestAccountKeyIsNormalized(t *testing.T) {
	m, _ := sessionEnv(t, perAccount(3, (&fakeClock{t: time.Unix(0, 0)}).now))
	for _, e := range []string{"alice@example.com", "ALICE@EXAMPLE.COM", " Alice@Example.com "} {
		m.loginFrom(t, "203.0.113.1", e, "wrong password number")
	}
	if rec := m.loginFrom(t, "203.0.113.1", "aLiCe@example.COM", "wrong password number"); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("4th attempt via another spelling = %d, want 429", rec.Code)
	}
	// Other accounts are unaffected.
	m.setPassword(t, m.userID(t, "bob@example.com"), "bobs own long password")
	if rec := m.loginFrom(t, "203.0.113.1", "bob@example.com", "bobs own long password"); rec.Code != http.StatusOK {
		t.Fatalf("bob while alice is throttled = %d", rec.Code)
	}
}

// Parallel guesses each hold an attempt while the password check runs, so
// exactly burst of them get through, however many arrive at once.
func TestPerAccountLimitIsExactUnderConcurrency(t *testing.T) {
	m, _ := sessionEnv(t, perAccount(5, (&fakeClock{t: time.Unix(0, 0)}).now))
	const n = 30
	codes := make([]int, n)
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			codes[i] = m.loginFrom(t, fmt.Sprintf("198.51.100.%d", i+1), "alice@example.com", fmt.Sprintf("parallel guess %02d", i)).Code
		}()
	}
	close(start)
	wg.Wait()
	count := map[int]int{}
	for _, c := range codes {
		count[c]++
	}
	if count[http.StatusUnauthorized] != 5 || count[http.StatusTooManyRequests] != n-5 {
		t.Fatalf("got %v, want exactly 5×401 and %d×429", count, n-5)
	}
}

func (m *moneyEnv) userID(t *testing.T, email string) string {
	t.Helper()
	var id string
	if err := m.db.Owner.QueryRow(t.Context(), `SELECT id FROM users WHERE email = $1`, email).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

func (m *moneyEnv) changePassword(t *testing.T, token, current, next string) *httptest.ResponseRecorder {
	t.Helper()
	return m.postJSON(t, "/api/v1/me/password", token, fmt.Sprintf(`{"current_password":%q,"new_password":%q}`, current, next))
}

func TestChangePassword(t *testing.T) {
	m, _ := sessionEnv(t, httpapi.Limits{})
	_, phone := m.login(t, "alice@example.com", alicePassword)
	_, laptop := m.login(t, "alice@example.com", alicePassword)

	rec := m.changePassword(t, phone.AccessToken, alicePassword, "a fresh river of plums")
	if rec.Code != http.StatusOK {
		t.Fatalf("change = %d %s", rec.Code, rec.Body)
	}
	var fresh tokens
	_ = json.Unmarshal(rec.Body.Bytes(), &fresh)
	if rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("token response cacheable")
	}
	// This device continues with the fresh session; every other one ends.
	if code, _ := m.meStatus(t, fresh.AccessToken); code != http.StatusOK {
		t.Fatalf("fresh access token = %d", code)
	}
	for name, tok := range map[string]string{"phone (old)": phone.AccessToken, "laptop": laptop.AccessToken} {
		if code, _ := m.meStatus(t, tok); code != http.StatusUnauthorized {
			t.Errorf("%s access token after change = %d", name, code)
		}
	}
	if r, _ := m.refresh(t, laptop.RefreshToken); r.Code != http.StatusUnauthorized {
		t.Fatalf("laptop refresh after change = %d", r.Code)
	}
	if r, _ := m.login(t, "alice@example.com", alicePassword); r.Code != http.StatusUnauthorized {
		t.Fatal("old password still works")
	}
	if r, _ := m.login(t, "alice@example.com", "a fresh river of plums"); r.Code != http.StatusOK {
		t.Fatal("new password does not work")
	}
	if n := m.count(t, `SELECT count(*) FROM audit_log WHERE action = 'user.password_change' AND outcome = 'SUCCESS'`); n != 1 {
		t.Fatalf("success audited %d times", n)
	}
	// An API token can change the password too (and gets a session back).
	if r := m.changePassword(t, m.aliceToken, "a fresh river of plums", "another quiet orbit"); r.Code != http.StatusOK {
		t.Fatalf("change with API token = %d %s", r.Code, r.Body)
	}
	// Each change emails the user (ADR 0017).
	if n := m.count(t, `SELECT count(*) FROM outbox_events WHERE event_type = 'security.password_changed' AND payload->>'user_id' = $1`, m.userID(t, "alice@example.com")); n != 2 {
		t.Fatalf("%d password_changed events, want 2", n)
	}
}

func TestChangePasswordRejects(t *testing.T) {
	m, _ := sessionEnv(t, httpapi.Limits{})
	_, tk := m.login(t, "alice@example.com", alicePassword)
	for _, tc := range []struct {
		name, current, next string
		status              int
		code                string
	}{
		{"wrong current password", "not my password at all", "a fresh river of plums", 403, "INVALID_CURRENT_PASSWORD"},
		{"unchanged", alicePassword, alicePassword, 400, "PASSWORD_UNCHANGED"},
		{"unchanged after normalization", alicePassword, strings.Replace(alicePassword, "plum", "ｐｌｕｍ", 1), 400, "PASSWORD_UNCHANGED"},
		{"too short", alicePassword, "short-one", 400, "WEAK_PASSWORD"},
		{"common", alicePassword, "Password12345", 400, "WEAK_PASSWORD"},
		{"contains the email", alicePassword, "secret alice@example.com", 400, "WEAK_PASSWORD"},
		{"sequence", alicePassword, "abcdefghijklmn", 400, "WEAK_PASSWORD"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			wantError(t, m.changePassword(t, tk.AccessToken, tc.current, tc.next), tc.status, tc.code)
		})
	}
	// Nothing changed: the original password and session still work.
	if code, _ := m.meStatus(t, tk.AccessToken); code != http.StatusOK {
		t.Fatalf("session after rejected changes = %d", code)
	}
	if r, _ := m.login(t, "alice@example.com", alicePassword); r.Code != http.StatusOK {
		t.Fatal("password changed by a rejected request")
	}
	// The WEAK_PASSWORD message says which rule failed.
	rec := m.changePassword(t, tk.AccessToken, alicePassword, "Password12345")
	if msg := decodeError(t, rec).Message; !strings.Contains(msg, "common") {
		t.Fatalf("weak-password message %q does not say why", msg)
	}
	// Strict body: a user_id field (changing someone else's) is refused.
	body := fmt.Sprintf(`{"current_password":%q,"new_password":"a fresh river of plums","user_id":%q}`, alicePassword, m.userID(t, "bob@example.com"))
	if r := m.postJSON(t, "/api/v1/me/password", tk.AccessToken, body); r.Code != http.StatusBadRequest {
		t.Fatalf("extra user_id field = %d, want 400", r.Code)
	}
	// Without a password set: 409. Without a token: 401.
	wantError(t, m.changePassword(t, m.bobToken, "anything at all here", "a fresh river of plums"), http.StatusConflict, "PASSWORD_NOT_SET")
	if r := m.changePassword(t, "", alicePassword, "a fresh river of plums"); r.Code != http.StatusUnauthorized {
		t.Fatalf("no token = %d", r.Code)
	}
	// Nothing changed, so nobody is emailed.
	if n := m.count(t, `SELECT count(*) FROM outbox_events WHERE event_type = 'security.password_changed'`); n != 0 {
		t.Fatalf("%d password_changed events after refused changes", n)
	}
}

// A stolen access token cannot brute-force the current password: wrong
// guesses use the account's attempts, then even the right one is refused.
func TestChangePasswordCannotBruteForceCurrent(t *testing.T) {
	clk := &fakeClock{t: time.Unix(0, 0)}
	m, _ := sessionEnv(t, perAccount(3, clk.now))
	_, tk := m.login(t, "alice@example.com", alicePassword) // refunds: uses no attempt
	for i := 0; i < 3; i++ {
		wantError(t, m.changePassword(t, tk.AccessToken, fmt.Sprintf("guess the current %d", i), "a fresh river of plums"), 403, "INVALID_CURRENT_PASSWORD")
	}
	wantError(t, m.changePassword(t, tk.AccessToken, alicePassword, "a fresh river of plums"), 429, "RATE_LIMITED")
	// The same bucket guards login.
	if r := m.loginFrom(t, "203.0.113.9", "alice@example.com", alicePassword); r.Code != http.StatusTooManyRequests {
		t.Fatalf("login while password-change guessing is throttled = %d", r.Code)
	}
}

// Two devices change the password at the same moment: exactly one wins.
func TestConcurrentPasswordChanges(t *testing.T) {
	m, _ := sessionEnv(t, httpapi.Limits{})
	_, a := m.login(t, "alice@example.com", alicePassword)
	_, b := m.login(t, "alice@example.com", alicePassword)
	var wg sync.WaitGroup
	codes := make([]int, 2)
	start := make(chan struct{})
	for i, tc := range []struct{ tok, next string }{{a.AccessToken, "first device password"}, {b.AccessToken, "second device password"}} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			codes[i] = m.changePassword(t, tc.tok, alicePassword, tc.next).Code
		}()
	}
	close(start)
	wg.Wait()
	ok, conflict := 0, 0
	for _, c := range codes {
		switch c {
		case http.StatusOK:
			ok++
		case http.StatusConflict, http.StatusUnauthorized: // 401: the winner already revoked the loser's token
			conflict++
		}
	}
	if ok != 1 || conflict != 1 {
		t.Fatalf("codes %v: want exactly one success", codes)
	}
	works := 0
	for _, pw := range []string{"first device password", "second device password"} {
		if r, _ := m.login(t, "alice@example.com", pw); r.Code == http.StatusOK {
			works++
		}
	}
	if works != 1 {
		t.Fatalf("%d of the two new passwords work, want exactly 1", works)
	}
	// The loser rolled back, its email with it.
	if n := m.count(t, `SELECT count(*) FROM outbox_events WHERE event_type = 'security.password_changed'`); n != 1 {
		t.Fatalf("%d password_changed events, want 1", n)
	}
}

// Hostile inputs against the authentication endpoints. None may succeed,
// return 5xx, or leak whether an account exists.
func TestHostileAuthInputs(t *testing.T) {
	m, _ := sessionEnv(t, httpapi.Limits{})
	_, tk := m.login(t, "alice@example.com", alicePassword)

	for _, tc := range []struct {
		name, body string
		want       int
	}{
		{"duplicate password key", fmt.Sprintf(`{"email":"alice@example.com","password":"wrong","password":%q}`, alicePassword), 400},
		{"case-variant key", fmt.Sprintf(`{"email":"alice@example.com","Password":%q}`, alicePassword), 400},
		{"extra role field", fmt.Sprintf(`{"email":"alice@example.com","password":%q,"role":"ADMIN"}`, alicePassword), 400},
		{"password as number", `{"email":"alice@example.com","password":123456789012}`, 400},
		{"password null", `{"email":"alice@example.com","password":null}`, 400},
		{"email as array", fmt.Sprintf(`{"email":["alice@example.com"],"password":%q}`, alicePassword), 400},
		{"body over 1 KiB", fmt.Sprintf(`{"email":"alice@example.com","password":%q}`, strings.Repeat("p", 2000)), 400},
		{"Cyrillic lookalike email", fmt.Sprintf(`{"email":"аlice@example.com","password":%q}`, alicePassword), 401},
		{"SQL in email", fmt.Sprintf(`{"email":"' OR '1'='1","password":%q}`, alicePassword), 401},
		{"SQL wildcard email", fmt.Sprintf(`{"email":"%%@example.com","password":%q}`, alicePassword), 401},
		{"NUL in email", fmt.Sprintf(`{"email":"alice@example.com\u0000","password":%q}`, alicePassword), 401},
		{"NUL after password", fmt.Sprintf(`{"email":"alice@example.com","password":"%s\u0000"}`, alicePassword), 401},
		{"password over 256 bytes", fmt.Sprintf(`{"email":"alice@example.com","password":%q}`, strings.Repeat("x", 300)), 401},
		{"password prefix", fmt.Sprintf(`{"email":"alice@example.com","password":%q}`, alicePassword[:len(alicePassword)-1]), 401},
	} {
		t.Run("login: "+tc.name, func(t *testing.T) {
			rec := m.postJSON(t, "/api/v1/auth/login", "", tc.body)
			if rec.Code != tc.want {
				t.Fatalf("status %d, want %d: %s", rec.Code, tc.want, rec.Body)
			}
		})
	}

	// Tokens in the wrong place.
	for name, tc := range map[string]struct {
		path, bearer, body string
	}{
		"refresh token as bearer":            {"/api/v1/me", tk.RefreshToken, ""},
		"refresh token on logout-all":        {"/api/v1/auth/logout-all", tk.RefreshToken, ""},
		"access token as refresh token":      {"/api/v1/auth/refresh", "", fmt.Sprintf(`{"refresh_token":%q}`, tk.AccessToken)},
		"api token as refresh token":         {"/api/v1/auth/refresh", "", fmt.Sprintf(`{"refresh_token":%q}`, m.aliceToken)},
		"refresh token with a trailing char": {"/api/v1/auth/refresh", "", fmt.Sprintf(`{"refresh_token":%q}`, tk.RefreshToken+"x")},
	} {
		t.Run(name, func(t *testing.T) {
			method := http.MethodPost
			if tc.path == "/api/v1/me" {
				method = http.MethodGet
			}
			rec := m.send(t, method, tc.path, tc.bearer, nil, tc.body)
			if rec.Code != http.StatusUnauthorized {
				t.Fatalf("status %d, want 401: %s", rec.Code, rec.Body)
			}
		})
	}
	// None of that disturbed the real session.
	if code, _ := m.meStatus(t, tk.AccessToken); code != http.StatusOK {
		t.Fatalf("real session after hostile inputs = %d", code)
	}
	if r, _ := m.refresh(t, tk.RefreshToken); r.Code != http.StatusOK {
		t.Fatalf("real refresh after hostile inputs = %d", r.Code)
	}
}

// A NUL byte in a request must not let it escape the audit log: PostgreSQL
// text and jsonb cannot store NUL, so an unsanitized value makes the audit
// insert fail (and best-effort writes only log that).
func TestNULCannotEvadeTheAuditLog(t *testing.T) {
	m, _ := sessionEnv(t, httpapi.Limits{})
	audits := func() int {
		return m.count(t, `SELECT count(*) FROM audit_log WHERE action IN ('auth.failure', 'auth.login')`)
	}
	before := audits()
	m.send(t, http.MethodGet, "/api/v1/accounts/x%00y", "fct_forged", nil, "")
	m.send(t, http.MethodGet, "/api/v1/payments/%00", "", nil, "")
	m.postJSON(t, "/api/v1/auth/login", "", `{"email":"alice@example.com\u0000","password":"some wrong password"}`)
	if got := audits() - before; got != 3 {
		t.Fatalf("3 failed requests containing NUL wrote %d audit rows, want 3", got)
	}
	// The stored value keeps the evidence, with NUL made visible.
	if n := m.count(t, `SELECT count(*) FROM audit_log WHERE details->>'path' = '/api/v1/accounts/x' || chr(65533) || 'y'`); n != 1 {
		t.Fatalf("sanitized path not found in the audit log")
	}
	// A path matching no route is a plain 404 (no authentication attempt,
	// nothing to audit), with or without NUL.
	if rec := m.send(t, http.MethodGet, "/api/v1/me%00", "", nil, ""); rec.Code != http.StatusNotFound {
		t.Fatalf("unmatched path = %d, want 404", rec.Code)
	}
}

// One client sending many logins is refused BEFORE the slow password hash,
// whichever accounts it targets: otherwise it could keep every hashing slot
// busy and queue everyone else's login. Other clients are unaffected.
func TestLoginAttemptsPerIPAreLimitedBeforeHashing(t *testing.T) {
	clk := &fakeClock{t: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}
	m, _ := sessionEnv(t, httpapi.Limits{LoginPerIP: ratelimit.New(1.0/60, 3, 1000).WithClock(clk.now)})
	for i := 0; i < 3; i++ {
		email := fmt.Sprintf("nobody%d@example.com", i) // a different account each time
		if rec := m.loginFrom(t, "203.0.113.9", email, "wrong guess number 1"); rec.Code != http.StatusUnauthorized {
			t.Fatalf("attempt %d = %d, want 401", i, rec.Code)
		}
	}
	start := time.Now()
	for i := 0; i < 20; i++ {
		limited(t, m.loginFrom(t, "203.0.113.9", "spray@example.com", "wrong guess number 2"))
	}
	// argon2id takes tens of milliseconds per attempt; 20 refusals that
	// skipped it take a few milliseconds in all.
	if d := time.Since(start); d > 300*time.Millisecond {
		t.Errorf("20 refused attempts took %s: the password was still hashed", d)
	}
	// Even the right password, from this client, waits for the refill.
	limited(t, m.loginFrom(t, "203.0.113.9", "alice@example.com", alicePassword))
	if rec := m.loginFrom(t, "198.51.100.1", "alice@example.com", alicePassword); rec.Code != http.StatusOK {
		t.Fatalf("another client = %d, want 200", rec.Code)
	}
	clk.add(61 * time.Second)
	if rec := m.loginFrom(t, "203.0.113.9", "alice@example.com", alicePassword); rec.Code != http.StatusOK {
		t.Fatalf("after refill = %d, want 200", rec.Code)
	}
}
