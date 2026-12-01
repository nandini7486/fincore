package httpapi_test

import (
	"context"
	"fmt"
	"net/http"
	"sync"
	"testing"

	"github.com/nandini7486/fincore/backend/internal/httpapi"
)

func (m *moneyEnv) logout(t *testing.T, refresh string) {
	t.Helper()
	if rec := m.postJSON(t, "/api/v1/auth/logout", "", fmt.Sprintf(`{"refresh_token":%q}`, refresh)); rec.Code != http.StatusNoContent {
		t.Fatalf("logout = %d %s", rec.Code, rec.Body)
	}
}

// Signing out ends that session's access token at once, not 15 minutes
// later. Other sessions of the same user keep working.
func TestSignOutEndsTheAccessTokenAtOnce(t *testing.T) {
	m, _ := sessionEnv(t, httpapi.Limits{})
	_, a := m.login(t, "alice@example.com", alicePassword)
	_, b := m.login(t, "alice@example.com", alicePassword)
	m.logout(t, a.RefreshToken)
	if code, _ := m.meStatus(t, a.AccessToken); code != http.StatusUnauthorized {
		t.Fatalf("access token of a signed-out session = %d, want 401", code)
	}
	if code, _ := m.meStatus(t, b.AccessToken); code != http.StatusOK {
		t.Fatalf("access token of the other session = %d, want 200", code)
	}
}

// Every access token of a session dies with it: the ones from earlier
// refreshes too, and whichever of the session's refresh tokens is presented.
func TestSignOutWithAnOlderRefreshTokenEndsTheSession(t *testing.T) {
	m, _ := sessionEnv(t, httpapi.Limits{})
	_, first := m.login(t, "alice@example.com", alicePassword)
	_, second := m.refresh(t, first.RefreshToken)
	if code, _ := m.meStatus(t, second.AccessToken); code != http.StatusOK {
		t.Fatalf("refreshed access token = %d", code)
	}
	m.logout(t, first.RefreshToken)
	for name, tok := range map[string]string{"first": first.AccessToken, "second": second.AccessToken} {
		if code, _ := m.meStatus(t, tok); code != http.StatusUnauthorized {
			t.Errorf("%s access token after sign-out = %d, want 401", name, code)
		}
	}
	if rec, _ := m.refresh(t, second.RefreshToken); rec.Code != http.StatusUnauthorized {
		t.Fatalf("refresh after sign-out = %d", rec.Code)
	}
}

// A session ends a fixed time after sign-in, however often it is
// refreshed: rotation must not push the expiry forward.
func TestSessionLifetimeIsAbsolute(t *testing.T) {
	m, _ := sessionEnv(t, httpapi.Limits{})
	_, tk := m.login(t, "alice@example.com", alicePassword)
	m.owner(t, `UPDATE refresh_tokens SET expires_at = now() + interval '1 hour'`)
	rec, next := m.refresh(t, tk.RefreshToken)
	if rec.Code != http.StatusOK {
		t.Fatalf("refresh = %d", rec.Code)
	}
	if next.RefreshExpiresIn > 3600 {
		t.Fatalf("refresh extended the session to %ds, want at most 3600s", next.RefreshExpiresIn)
	}
	if n := m.count(t, `SELECT count(*) FROM refresh_tokens WHERE expires_at > now() + interval '1 hour 1 minute'`); n != 0 {
		t.Fatalf("%d refresh tokens outlive the session", n)
	}
}

// A refresh whose answer was lost (the page reloaded, the network dropped)
// is retried with the same token. That is not theft: within a short window
// the retry gets a new token instead of ending every session.
func TestRetryOfALostRefreshAnswer(t *testing.T) {
	m, _ := sessionEnv(t, httpapi.Limits{})
	_, other := m.login(t, "alice@example.com", alicePassword)
	_, tk := m.login(t, "alice@example.com", alicePassword)
	lost, _ := m.refresh(t, tk.RefreshToken) // the answer never arrives
	if lost.Code != http.StatusOK {
		t.Fatalf("first refresh = %d", lost.Code)
	}
	rec, retry := m.refresh(t, tk.RefreshToken)
	if rec.Code != http.StatusOK {
		t.Fatalf("retried refresh = %d %s, want 200", rec.Code, rec.Body)
	}
	if code, _ := m.meStatus(t, other.AccessToken); code != http.StatusOK {
		t.Fatalf("other session after a retried refresh = %d, want 200", code)
	}
	if rec, _ := m.refresh(t, retry.RefreshToken); rec.Code != http.StatusOK {
		t.Fatalf("token from the retry = %d, want 200", rec.Code)
	}
}

// The window does not hide theft: whoever holds the token the retry
// replaced, and presents it, ends every session.
func TestTokenReplacedByARetryIsAReuse(t *testing.T) {
	m, _ := sessionEnv(t, httpapi.Limits{})
	_, tk := m.login(t, "alice@example.com", alicePassword)
	_, firstAnswer := m.refresh(t, tk.RefreshToken)
	_, retry := m.refresh(t, tk.RefreshToken)
	rec, _ := m.refresh(t, firstAnswer.RefreshToken)
	wantError(t, rec, http.StatusUnauthorized, "REFRESH_TOKEN_REUSED")
	if code, _ := m.meStatus(t, retry.AccessToken); code != http.StatusUnauthorized {
		t.Fatalf("session after a reuse = %d, want 401", code)
	}
}

// After the window, presenting a spent token is a reuse, as before.
func TestSpentTokenAfterTheRetryWindowIsAReuse(t *testing.T) {
	m, _ := sessionEnv(t, httpapi.Limits{})
	_, tk := m.login(t, "alice@example.com", alicePassword)
	_, next := m.refresh(t, tk.RefreshToken)
	m.owner(t, `UPDATE refresh_tokens SET used_at = now() - interval '31 seconds' WHERE used_at IS NOT NULL`)
	rec, _ := m.refresh(t, tk.RefreshToken)
	wantError(t, rec, http.StatusUnauthorized, "REFRESH_TOKEN_REUSED")
	if code, _ := m.meStatus(t, next.AccessToken); code != http.StatusUnauthorized {
		t.Fatalf("session after a reuse = %d, want 401", code)
	}
}

// A signed-out session cannot be revived by a retry inside the window.
func TestRetryCannotReviveASignedOutSession(t *testing.T) {
	m, _ := sessionEnv(t, httpapi.Limits{})
	_, tk := m.login(t, "alice@example.com", alicePassword)
	_, _ = m.refresh(t, tk.RefreshToken)
	m.logout(t, tk.RefreshToken)
	rec, _ := m.refresh(t, tk.RefreshToken)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("retry after sign-out = %d, want 401", rec.Code)
	}
	if n := m.count(t, `SELECT count(*) FROM refresh_tokens WHERE revoked_at IS NULL`); n != 0 {
		t.Fatalf("%d live refresh tokens after sign-out", n)
	}
}

// Sign-out racing a refresh of the same session: whichever wins, nothing
// of the session survives.
func TestSignOutRacingRefreshLeavesNoSession(t *testing.T) {
	m, _ := sessionEnv(t, httpapi.Limits{})
	for i := 0; i < 20; i++ {
		_, tk := m.login(t, "alice@example.com", alicePassword)
		var wg sync.WaitGroup
		var got tokens
		wg.Add(2)
		go func() { defer wg.Done(); _, got = m.refresh(t, tk.RefreshToken) }()
		go func() { defer wg.Done(); m.logout(t, tk.RefreshToken) }()
		wg.Wait()
		if got.AccessToken != "" {
			if code, _ := m.meStatus(t, got.AccessToken); code != http.StatusUnauthorized {
				t.Fatalf("round %d: access token from a refresh that raced sign-out = %d", i, code)
			}
		}
		if n := m.count(t, `SELECT count(*) FROM refresh_tokens WHERE revoked_at IS NULL`); n != 0 {
			t.Fatalf("round %d: %d live refresh tokens after sign-out", i, n)
		}
	}
}

// When a session reaches its fixed end, its access tokens stop working
// too, even ones issued moments before.
func TestExpiredSessionEndsItsAccessToken(t *testing.T) {
	m, _ := sessionEnv(t, httpapi.Limits{})
	_, tk := m.login(t, "alice@example.com", alicePassword)
	m.owner(t, `UPDATE refresh_tokens SET expires_at = now() - interval '1 second', created_at = now() - interval '31 days'`)
	if code, _ := m.meStatus(t, tk.AccessToken); code != http.StatusUnauthorized {
		t.Fatalf("access token of an expired session = %d, want 401", code)
	}
}

// A spent token presented after the session expired is still a reuse: the
// expiry must not hide a theft.
func TestLateReuseAfterExpiryIsStillAReuse(t *testing.T) {
	m, _ := sessionEnv(t, httpapi.Limits{})
	_, tk := m.login(t, "alice@example.com", alicePassword)
	_, _ = m.refresh(t, tk.RefreshToken)
	_, other := m.login(t, "alice@example.com", alicePassword)
	m.pastRetryWindow(t)
	m.owner(t, `UPDATE refresh_tokens SET expires_at = now() - interval '1 second', created_at = now() - interval '31 days' WHERE family_id <> (
		SELECT family_id FROM refresh_tokens ORDER BY created_at DESC LIMIT 1)`)
	rec, _ := m.refresh(t, tk.RefreshToken)
	wantError(t, rec, http.StatusUnauthorized, "REFRESH_TOKEN_REUSED")
	if code, _ := m.meStatus(t, other.AccessToken); code != http.StatusUnauthorized {
		t.Fatalf("other session after a late reuse = %d, want 401", code)
	}
}

// Tokens are signed by us, so a bad session ID should never occur; if one
// does, the answer is 401, not a database error.
func TestAccessTokenWithAMalformedSessionIsRefused(t *testing.T) {
	m, signer := sessionEnv(t, httpapi.Limits{})
	for _, sid := range []string{"not-a-uuid", "00000000-0000-0000-0000-000000000000", "'; DROP TABLE users; --"} {
		tok, _, err := signer.Issue(m.aliceID(t), 1, sid)
		if err != nil {
			t.Fatal(err)
		}
		if code, _ := m.meStatus(t, tok); code != http.StatusUnauthorized {
			t.Fatalf("session %q = %d, want 401", sid, code)
		}
	}
}

// A session ID belonging to another user does not authenticate this one.
func TestAccessTokenCannotBorrowAnotherUsersSession(t *testing.T) {
	m, signer := sessionEnv(t, httpapi.Limits{})
	_, alice := m.login(t, "alice@example.com", alicePassword)
	var family, bobID string
	if err := m.db.Owner.QueryRow(context.Background(), `SELECT family_id FROM refresh_tokens LIMIT 1`).Scan(&family); err != nil {
		t.Fatal(err)
	}
	if err := m.db.Owner.QueryRow(context.Background(), `SELECT id FROM users WHERE email = 'bob@example.com'`).Scan(&bobID); err != nil {
		t.Fatal(err)
	}
	_ = alice
	tok, _, _ := signer.Issue(bobID, 1, family)
	if code, _ := m.meStatus(t, tok); code != http.StatusUnauthorized {
		t.Fatalf("bob with alice's session = %d, want 401", code)
	}
}
