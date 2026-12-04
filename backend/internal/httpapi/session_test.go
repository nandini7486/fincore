package httpapi_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nandini7486/fincore/backend/internal/auth"
	"github.com/nandini7486/fincore/backend/internal/httpapi"
	"github.com/nandini7486/fincore/backend/internal/platform/db"
	"github.com/nandini7486/fincore/backend/internal/ratelimit"
)

const alicePassword = "plum river quiet orbit"

type tokens struct {
	AccessToken      string `json:"access_token"`
	TokenType        string `json:"token_type"`
	ExpiresIn        int    `json:"expires_in"`
	RefreshToken     string `json:"refresh_token"`
	RefreshExpiresIn int    `json:"refresh_expires_in"`
}

// sessionEnv is a moneyEnv with password login enabled and alice's
// password set.
func sessionEnv(t *testing.T, limits httpapi.Limits) (*moneyEnv, *auth.Signer) {
	t.Helper()
	m := setupMoney(t)
	key, err := auth.GenerateSigningKey()
	if err != nil {
		t.Fatal(err)
	}
	signer, err := auth.NewSigner(key)
	if err != nil {
		t.Fatal(err)
	}
	m.handler = httpapi.NewRouter(httpapi.Deps{DB: m.db.App, Signer: signer, Limits: limits})
	m.setPassword(t, m.aliceID(t), alicePassword)
	return m, signer
}

func (m *moneyEnv) aliceID(t *testing.T) string {
	t.Helper()
	var id string
	if err := m.db.Owner.QueryRow(context.Background(), `SELECT id FROM users WHERE email = 'alice@example.com'`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

func (m *moneyEnv) setPassword(t *testing.T, userID, pw string) {
	t.Helper()
	if err := db.WithTx(context.Background(), m.db.App, func(tx pgx.Tx) error {
		return auth.SetPassword(context.Background(), tx, userID, pw)
	}); err != nil {
		t.Fatal(err)
	}
}

func (m *moneyEnv) postJSON(t *testing.T, path, token, body string) *httptest.ResponseRecorder {
	t.Helper()
	return m.send(t, http.MethodPost, path, token, nil, body)
}

func (m *moneyEnv) login(t *testing.T, email, pw string) (*httptest.ResponseRecorder, tokens) {
	t.Helper()
	rec := m.postJSON(t, "/api/v1/auth/login", "", fmt.Sprintf(`{"email":%q,"password":%q}`, email, pw))
	var tk tokens
	if rec.Code == http.StatusOK {
		if err := json.Unmarshal(rec.Body.Bytes(), &tk); err != nil {
			t.Fatal(err)
		}
	}
	return rec, tk
}

func (m *moneyEnv) refresh(t *testing.T, refresh string) (*httptest.ResponseRecorder, tokens) {
	t.Helper()
	rec := m.postJSON(t, "/api/v1/auth/refresh", "", fmt.Sprintf(`{"refresh_token":%q}`, refresh))
	var tk tokens
	if rec.Code == http.StatusOK {
		if err := json.Unmarshal(rec.Body.Bytes(), &tk); err != nil {
			t.Fatal(err)
		}
	}
	return rec, tk
}

func (m *moneyEnv) meStatus(t *testing.T, token string) (int, auth.Identity) {
	t.Helper()
	rec := m.do(t, http.MethodGet, "/api/v1/me", token, nil)
	var id auth.Identity
	if rec.Code == http.StatusOK {
		_ = json.Unmarshal(rec.Body.Bytes(), &id)
	}
	return rec.Code, id
}

func wantError(t *testing.T, rec *httptest.ResponseRecorder, status int, code string) {
	t.Helper()
	if rec.Code != status {
		t.Fatalf("status %d, want %d: %s", rec.Code, status, rec.Body)
	}
	if got := decodeError(t, rec).Code; got != code {
		t.Fatalf("code %s, want %s", got, code)
	}
}

func TestLoginAndUseAccessToken(t *testing.T) {
	m, _ := sessionEnv(t, httpapi.Limits{})
	rec, tk := m.login(t, "alice@example.com", alicePassword)
	if rec.Code != http.StatusOK {
		t.Fatalf("login = %d %s", rec.Code, rec.Body)
	}
	if tk.TokenType != "Bearer" || tk.ExpiresIn != 900 || tk.RefreshExpiresIn < 30*24*3600-5 || !strings.HasPrefix(tk.RefreshToken, "fcr_") {
		t.Fatalf("token response = %+v", tk)
	}
	if cc := rec.Header().Get("Cache-Control"); cc != "no-store" {
		t.Fatalf("Cache-Control = %q, want no-store", cc)
	}
	code, id := m.meStatus(t, tk.AccessToken)
	if code != http.StatusOK || id.Email != "alice@example.com" || id.AuthMethod != auth.AuthAccessToken {
		t.Fatalf("/me with access token = %d %+v", code, id)
	}
	// The access token moves money like an API token does.
	m.topUp(t, m.adminToken, m.aliceAcct, "10.00")
	if r := m.moneyPost(t, "/api/v1/payments", tk.AccessToken, newKey(), payBody(m.aliceAcct, m.bobAcct, "1.00")); r.Code != http.StatusCreated {
		t.Fatalf("payment with access token = %d %s", r.Code, r.Body)
	}
	// Case-insensitive email, like registration.
	if rec, _ := m.login(t, "ALICE@Example.COM", alicePassword); rec.Code != http.StatusOK {
		t.Fatalf("login with upper-case email = %d", rec.Code)
	}
	// The refresh token is not an access token.
	if code, _ := m.meStatus(t, tk.RefreshToken); code != http.StatusUnauthorized {
		t.Fatalf("refresh token used as bearer = %d, want 401", code)
	}
}

// Every way to fail looks the same: same status, code and message.
func TestLoginFailuresAreIndistinguishable(t *testing.T) {
	m, _ := sessionEnv(t, httpapi.Limits{})
	var bodies []string
	for _, tc := range []struct{ name, email, pw string }{
		{"wrong password", "alice@example.com", "wrong horse battery staple"},
		{"unknown email", "nobody@example.com", alicePassword},
		{"user without a password", "bob@example.com", alicePassword},
		{"password with trailing space", "alice@example.com", alicePassword + " "},
		{"very long password", "alice@example.com", strings.Repeat("a", 900)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec, _ := m.login(t, tc.email, tc.pw)
			wantError(t, rec, http.StatusUnauthorized, "INVALID_CREDENTIALS")
			var b struct {
				Error struct{ Code, Message string }
			}
			_ = json.Unmarshal(rec.Body.Bytes(), &b)
			bodies = append(bodies, b.Error.Code+"|"+b.Error.Message)
		})
	}
	for _, b := range bodies[1:] {
		if b != bodies[0] {
			t.Fatalf("failure responses differ: %q vs %q", b, bodies[0])
		}
	}
	if n := m.count(t, `SELECT count(*) FROM audit_log WHERE action = 'auth.login' AND outcome = 'FAILURE'`); n != 5 {
		t.Fatalf("login failures audited = %d, want 5", n)
	}
	for _, body := range []string{``, `{}`, `{"email":"alice@example.com"}`, `{"password":"x"}`, `{"email":"a","password":"b","role":"ADMIN"}`, `{"email":"a","email":"b","password":"c"}`} {
		if rec := m.postJSON(t, "/api/v1/auth/login", "", body); rec.Code != http.StatusBadRequest {
			t.Fatalf("login body %s = %d, want 400", body, rec.Code)
		}
	}
}

func TestRefreshRotates(t *testing.T) {
	m, _ := sessionEnv(t, httpapi.Limits{})
	_, first := m.login(t, "alice@example.com", alicePassword)
	rec, second := m.refresh(t, first.RefreshToken)
	if rec.Code != http.StatusOK || second.RefreshToken == first.RefreshToken || second.AccessToken == first.AccessToken {
		t.Fatalf("refresh = %d %+v", rec.Code, second)
	}
	if code, _ := m.meStatus(t, second.AccessToken); code != http.StatusOK {
		t.Fatalf("new access token = %d", code)
	}
	_, third := m.refresh(t, second.RefreshToken)
	if third.RefreshToken == "" {
		t.Fatal("second rotation failed")
	}
	// Same family throughout.
	if n := m.count(t, `SELECT count(DISTINCT family_id) FROM refresh_tokens`); n != 1 {
		t.Fatalf("families = %d, want 1", n)
	}
}

// Reusing a rotated refresh token means it was copied: every session of the
// user ends, including access tokens already issued.
func TestRefreshReuseEndsEverySession(t *testing.T) {
	m, _ := sessionEnv(t, httpapi.Limits{})
	_, phone := m.login(t, "alice@example.com", alicePassword)
	_, laptop := m.login(t, "alice@example.com", alicePassword) // another device
	_, rotated := m.refresh(t, phone.RefreshToken)
	m.pastRetryWindow(t)

	rec, _ := m.refresh(t, phone.RefreshToken) // the copied, already-used token
	wantError(t, rec, http.StatusUnauthorized, "REFRESH_TOKEN_REUSED")

	for name, tok := range map[string]string{"rotated access": rotated.AccessToken, "laptop access": laptop.AccessToken, "phone access": phone.AccessToken} {
		if code, _ := m.meStatus(t, tok); code != http.StatusUnauthorized {
			t.Errorf("%s still works after reuse: %d", name, code)
		}
	}
	for name, tok := range map[string]string{"rotated refresh": rotated.RefreshToken, "laptop refresh": laptop.RefreshToken} {
		if rec, _ := m.refresh(t, tok); rec.Code != http.StatusUnauthorized {
			t.Errorf("%s still works after reuse: %d", name, rec.Code)
		}
	}
	if n := m.count(t, `SELECT count(*) FROM audit_log WHERE action = 'auth.refresh_reuse'`); n != 1 {
		t.Fatalf("reuse audited %d times, want 1", n)
	}
	// The user is emailed (ADR 0017): one event, in the revoking transaction.
	if n := m.count(t, `SELECT count(*) FROM outbox_events WHERE event_type = 'security.sessions_ended' AND payload->>'user_id' = $1`, m.userID(t, "alice@example.com")); n != 1 {
		t.Fatalf("%d sessions_ended events, want 1", n)
	}
	// The user can log in again.
	if rec, _ := m.login(t, "alice@example.com", alicePassword); rec.Code != http.StatusOK {
		t.Fatalf("login after reuse = %d", rec.Code)
	}
	// The API token is a separate credential and keeps working.
	if code, _ := m.meStatus(t, m.aliceToken); code != http.StatusOK {
		t.Fatalf("API token after reuse = %d", code)
	}
}

// pastRetryWindow ages every spent refresh token beyond the retry window,
// so presenting one again is a reuse rather than a retry.
func (m *moneyEnv) pastRetryWindow(t *testing.T) {
	t.Helper()
	m.owner(t, `UPDATE refresh_tokens SET used_at = used_at - interval '1 minute' WHERE used_at IS NOT NULL`)
}

// N simultaneous refreshes with one token (a client retrying a request it
// thinks was lost): each is served in turn, exactly one token stays usable,
// and every token handed out before it now counts as spent: presenting one
// is a reuse that ends the session.
func TestConcurrentRefreshWithOneToken(t *testing.T) {
	m, _ := sessionEnv(t, httpapi.Limits{})
	_, tk := m.login(t, "alice@example.com", alicePassword)
	const n = 8
	got := make([]tokens, n)
	codes := make([]int, n)
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			var rec *httptest.ResponseRecorder
			rec, got[i] = m.refresh(t, tk.RefreshToken)
			codes[i] = rec.Code
		}()
	}
	close(start)
	wg.Wait()
	for _, c := range codes {
		if c != http.StatusOK {
			t.Fatalf("concurrent retries within the window = %v, want all 200", codes)
		}
	}
	if live := m.count(t, `SELECT count(*) FROM refresh_tokens WHERE revoked_at IS NULL AND used_at IS NULL`); live != 1 {
		t.Fatalf("%d usable refresh tokens, want exactly 1", live)
	}
	var stale string
	for _, g := range got {
		if m.count(t, `SELECT count(*) FROM refresh_tokens WHERE token_hash = $1 AND used_at IS NOT NULL`, auth.HashToken(g.RefreshToken)) == 1 {
			stale = g.RefreshToken
			break
		}
	}
	if stale == "" {
		t.Fatal("no handed-out token was spent")
	}
	rec, _ := m.refresh(t, stale)
	wantError(t, rec, http.StatusUnauthorized, "REFRESH_TOKEN_REUSED")
	if live := m.count(t, `SELECT count(*) FROM refresh_tokens WHERE revoked_at IS NULL`); live != 0 {
		t.Fatalf("%d live refresh tokens after a reuse, want 0", live)
	}
}

func TestRefreshRejects(t *testing.T) {
	m, _ := sessionEnv(t, httpapi.Limits{})
	_, tk := m.login(t, "alice@example.com", alicePassword)
	m.owner(t, `UPDATE refresh_tokens SET expires_at = now() - interval '1 second', created_at = now() - interval '31 days'`)
	rec, _ := m.refresh(t, tk.RefreshToken)
	wantError(t, rec, http.StatusUnauthorized, "INVALID_REFRESH_TOKEN")

	for _, bad := range []string{"fcr_unknown", "fct_" + strings.Repeat("a", 43), tk.AccessToken, strings.Repeat("x", 5000)} {
		rec, _ := m.refresh(t, bad)
		if rec.Code != http.StatusUnauthorized && rec.Code != http.StatusBadRequest {
			t.Fatalf("refresh with %.12q = %d", bad, rec.Code)
		}
	}
}

func TestLogout(t *testing.T) {
	m, _ := sessionEnv(t, httpapi.Limits{})
	_, a := m.login(t, "alice@example.com", alicePassword)
	_, b := m.login(t, "alice@example.com", alicePassword)
	if rec := m.postJSON(t, "/api/v1/auth/logout", "", fmt.Sprintf(`{"refresh_token":%q}`, a.RefreshToken)); rec.Code != http.StatusNoContent {
		t.Fatalf("logout = %d", rec.Code)
	}
	if rec, _ := m.refresh(t, a.RefreshToken); rec.Code != http.StatusUnauthorized {
		t.Fatalf("refresh after logout = %d", rec.Code)
	}
	// Logout ends one session: the other device keeps working.
	if rec, _ := m.refresh(t, b.RefreshToken); rec.Code != http.StatusOK {
		t.Fatalf("other session after logout = %d", rec.Code)
	}
	// Unknown or garbage tokens get the same 204 (no validity oracle).
	for _, tok := range []string{"fcr_unknown", "junk", a.RefreshToken} {
		if rec := m.postJSON(t, "/api/v1/auth/logout", "", fmt.Sprintf(`{"refresh_token":%q}`, tok)); rec.Code != http.StatusNoContent {
			t.Fatalf("logout %q = %d, want 204", tok, rec.Code)
		}
	}
}

// Logout everywhere: outstanding access tokens stop working at once, not
// when they expire.
func TestLogoutAllRevokesAccessTokensImmediately(t *testing.T) {
	m, _ := sessionEnv(t, httpapi.Limits{})
	_, a := m.login(t, "alice@example.com", alicePassword)
	_, b := m.login(t, "alice@example.com", alicePassword)
	if rec := m.postJSON(t, "/api/v1/auth/logout-all", a.AccessToken, ""); rec.Code != http.StatusNoContent {
		t.Fatalf("logout-all = %d %s", rec.Code, rec.Body)
	}
	for name, tok := range map[string]string{"a": a.AccessToken, "b": b.AccessToken} {
		if code, _ := m.meStatus(t, tok); code != http.StatusUnauthorized {
			t.Errorf("access token %s after logout-all = %d", name, code)
		}
	}
	if rec, _ := m.refresh(t, b.RefreshToken); rec.Code != http.StatusUnauthorized {
		t.Fatalf("refresh after logout-all = %d", rec.Code)
	}
	if rec := m.postJSON(t, "/api/v1/auth/logout-all", "", ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("logout-all without a token = %d", rec.Code)
	}
}

func TestPasswordChangeEndsSessions(t *testing.T) {
	m, _ := sessionEnv(t, httpapi.Limits{})
	_, tk := m.login(t, "alice@example.com", alicePassword)
	m.setPassword(t, m.aliceID(t), "a brand new long password")
	if code, _ := m.meStatus(t, tk.AccessToken); code != http.StatusUnauthorized {
		t.Fatalf("old access token after password change = %d", code)
	}
	if rec, _ := m.login(t, "alice@example.com", alicePassword); rec.Code != http.StatusUnauthorized {
		t.Fatalf("old password still works: %d", rec.Code)
	}
	if rec, _ := m.login(t, "alice@example.com", "a brand new long password"); rec.Code != http.StatusOK {
		t.Fatalf("new password = %d", rec.Code)
	}
}

// Role is read from the database on every request, not from the token, so
// demoting an admin applies to tokens already issued.
func TestRoleChangeAppliesToIssuedTokens(t *testing.T) {
	m, _ := sessionEnv(t, httpapi.Limits{})
	m.owner(t, `UPDATE users SET role = 'ADMIN' WHERE email = 'alice@example.com'`)
	_, tk := m.login(t, "alice@example.com", alicePassword)
	if r := m.moneyPost(t, "/api/v1/accounts/"+m.bobAcct+"/topups", tk.AccessToken, newKey(), topUpBody("1.00")); r.Code != http.StatusCreated {
		t.Fatalf("admin top-up with access token = %d", r.Code)
	}
	m.owner(t, `UPDATE users SET role = 'USER' WHERE email = 'alice@example.com'`)
	if r := m.moneyPost(t, "/api/v1/accounts/"+m.bobAcct+"/topups", tk.AccessToken, newKey(), topUpBody("1.00")); r.Code != http.StatusForbidden {
		t.Fatalf("demoted admin's existing token = %d, want 403", r.Code)
	}
}

func TestLoginDisabledWithoutSigningKey(t *testing.T) {
	m := setupMoney(t)
	rec := m.postJSON(t, "/api/v1/auth/login", "", `{"email":"alice@example.com","password":"whatever-long"}`)
	wantError(t, rec, http.StatusServiceUnavailable, "LOGIN_NOT_CONFIGURED")
	// A JWT-shaped bearer token is simply invalid.
	if code, _ := m.meStatus(t, "eyJhbGciOiJFZERTQSJ9.e30.x"); code != http.StatusUnauthorized {
		t.Fatalf("JWT without a signer = %d", code)
	}
	// Logout answers like login and refresh: there are no sessions to end.
	rec = m.postJSON(t, "/api/v1/auth/logout", "", `{"refresh_token":"fcr_x"}`)
	wantError(t, rec, http.StatusServiceUnavailable, "LOGIN_NOT_CONFIGURED")
}

// Password guessing is bounded by the per-IP failure limit, unaudited beyond it.
func TestLoginFailuresAreRateLimited(t *testing.T) {
	m, _ := sessionEnv(t, httpapi.Limits{AuthFailures: ratelimit.New(1.0/60, 3, 100)})
	audits := func() int { return m.count(t, `SELECT count(*) FROM audit_log WHERE action = 'auth.login'`) }
	before := audits()
	for i := 0; i < 3; i++ {
		rec, _ := m.login(t, "alice@example.com", fmt.Sprintf("guess number %d!", i))
		wantError(t, rec, http.StatusUnauthorized, "INVALID_CREDENTIALS")
	}
	for i := 0; i < 20; i++ {
		rec, _ := m.login(t, "alice@example.com", fmt.Sprintf("guess number %d!", i+3))
		wantError(t, rec, http.StatusTooManyRequests, "RATE_LIMITED")
	}
	if got := audits() - before; got != 3 {
		t.Fatalf("23 failed logins wrote %d audit rows, want 3", got)
	}
	// The correct password still works from that IP: only failures are limited.
	if rec, _ := m.login(t, "alice@example.com", alicePassword); rec.Code != http.StatusOK {
		t.Fatalf("correct password from a limited IP = %d", rec.Code)
	}
}

// Response time must not reveal whether an email exists: an unknown email
// and a user without a password cost one argon2id verification, like a wrong
// password. Measured interleaved and best-of-9, so machine load affects all
// three cases alike.
func TestLoginTimingDoesNotRevealEmails(t *testing.T) {
	m, _ := sessionEnv(t, httpapi.Limits{})
	m.login(t, "nobody@example.com", "warm up the dummy hash")                       // first call builds it
	emails := []string{"alice@example.com", "nobody@example.com", "bob@example.com"} // wrong pw; unknown; no password
	best := make([]time.Duration, len(emails))
	for i := range best {
		best[i] = time.Hour
	}
	for round := 0; round < 9; round++ {
		for i, email := range emails {
			start := time.Now()
			rec, _ := m.login(t, email, "definitely wrong password")
			best[i] = min(best[i], time.Since(start))
			if rec.Code != http.StatusUnauthorized {
				t.Fatalf("login %s = %d", email, rec.Code)
			}
		}
	}
	for i := 1; i < len(emails); i++ {
		if r := float64(best[i]) / float64(best[0]); r < 0.5 || r > 2 {
			t.Errorf("%s took %v vs wrong password %v (ratio %.2f): timing reveals the account", emails[i], best[i], best[0], r)
		}
	}
	if best[0] < 5*time.Millisecond {
		t.Fatalf("a wrong password took only %v: is the password really hashed?", best[0])
	}
}

// lockWaiters counts this database's sessions blocked on a lock.
func (m *moneyEnv) lockWaiters(t *testing.T) int {
	t.Helper()
	return m.count(t, `SELECT count(*) FROM pg_stat_activity
		WHERE datname = current_database() AND wait_event_type = 'Lock' AND pid <> pg_backend_pid()`)
}

func (m *moneyEnv) waitForLockWaiters(t *testing.T, n int) {
	t.Helper()
	deadline := time.Now().Add(1500 * time.Millisecond) // inside lock_timeout (2s)
	for m.lockWaiters(t) < n {
		if time.Now().After(deadline) {
			t.Fatalf("never saw %d sessions waiting on a lock", n)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// A refresh racing a logout-all must not leave a working session behind.
// The interleaving is forced: a third session holds the refresh token's row,
// so the refresh is stopped mid-transaction while logout-all runs. Before
// the fix, logout-all never saw the token the refresh then inserted, and an
// attacker refreshing a stolen token in a loop outlived logout-all (and a
// password change, which uses the same RevokeAll).
func TestRefreshRacingLogoutAllLeavesNoSession(t *testing.T) {
	m, _ := sessionEnv(t, httpapi.Limits{})
	_, a := m.login(t, "alice@example.com", alicePassword)
	ctx := context.Background()

	blocker, err := m.db.Owner.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = blocker.Rollback(ctx) }()
	if _, err := blocker.Exec(ctx, `SELECT 1 FROM refresh_tokens WHERE token_hash = $1 FOR UPDATE`,
		auth.HashToken(a.RefreshToken)); err != nil {
		t.Fatal(err)
	}

	type refreshed struct {
		code int
		tk   tokens
	}
	refreshDone := make(chan refreshed, 1)
	go func() {
		rec, tk := m.refresh(t, a.RefreshToken)
		refreshDone <- refreshed{rec.Code, tk}
	}()
	m.waitForLockWaiters(t, 1)
	logoutDone := make(chan int, 1)
	go func() { logoutDone <- m.postJSON(t, "/api/v1/auth/logout-all", a.AccessToken, "").Code }()
	m.waitForLockWaiters(t, 2)
	_ = blocker.Rollback(ctx)

	r := <-refreshDone
	if code := <-logoutDone; code != http.StatusNoContent {
		t.Fatalf("logout-all = %d", code)
	}
	if r.code != http.StatusOK {
		return // refused outright: no session survives
	}
	if code, _ := m.meStatus(t, r.tk.AccessToken); code != http.StatusUnauthorized {
		t.Errorf("access token from the racing refresh = %d after logout-all, want 401", code)
	}
	if rec, _ := m.refresh(t, r.tk.RefreshToken); rec.Code != http.StatusUnauthorized {
		t.Fatalf("refresh token from the racing refresh = %d after logout-all, want 401", rec.Code)
	}
}

// Logout audits only a logout that ended a session. Repeating it with the
// same token writes nothing, so one token cannot grow the append-only audit
// log without limit.
func TestRepeatedLogoutIsAuditedOnce(t *testing.T) {
	m, _ := sessionEnv(t, httpapi.Limits{})
	_, a := m.login(t, "alice@example.com", alicePassword)
	for i := 0; i < 10; i++ {
		if rec := m.postJSON(t, "/api/v1/auth/logout", "", fmt.Sprintf(`{"refresh_token":%q}`, a.RefreshToken)); rec.Code != http.StatusNoContent {
			t.Fatalf("logout %d = %d", i, rec.Code)
		}
	}
	if n := m.count(t, `SELECT count(*) FROM audit_log WHERE action = 'auth.logout'`); n != 1 {
		t.Fatalf("10 logouts with one token wrote %d audit rows, want 1", n)
	}
}
