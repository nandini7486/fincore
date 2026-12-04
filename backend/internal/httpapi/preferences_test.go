package httpapi_test

import (
	"encoding/json"
	"net/http"
	"testing"
)

func (m *moneyEnv) preferences(t *testing.T, token string) (int, *bool) {
	t.Helper()
	rec := m.send(t, http.MethodGet, "/api/v1/me/preferences", token, nil, "")
	var body struct {
		EmailReceipts *bool `json:"email_receipts"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &body)
	return rec.Code, body.EmailReceipts
}

// Receipts are on by default; a user turns them off and on for themselves
// only, and each change is audited (ADR 0017).
func TestEmailReceiptsPreference(t *testing.T) {
	m := setupMoney(t)
	if code, on := m.preferences(t, m.aliceToken); code != http.StatusOK || on == nil || !*on {
		t.Fatalf("default = %d, %v", code, on)
	}
	rec := m.send(t, http.MethodPut, "/api/v1/me/preferences", m.aliceToken, nil, `{"email_receipts":false}`)
	if rec.Code != http.StatusOK || rec.Body.String() != "{\"email_receipts\":false}\n" {
		t.Fatalf("put = %d %s", rec.Code, rec.Body)
	}
	if _, on := m.preferences(t, m.aliceToken); on == nil || *on {
		t.Fatal("still on")
	}
	if _, on := m.preferences(t, m.bobToken); on == nil || !*on {
		t.Fatal("bob's changed too")
	}
	if n := m.count(t, `SELECT count(*) FROM users WHERE email_receipts = false`); n != 1 {
		t.Fatalf("%d users with receipts off", n)
	}
	if n := m.count(t, `SELECT count(*) FROM audit_log WHERE action = 'user.preferences_update' AND details->>'email_receipts' = 'false' AND actor_user_id = $1`, m.userID(t, "alice@example.com")); n != 1 {
		t.Fatalf("audit rows = %d", n)
	}
	if rec := m.send(t, http.MethodPut, "/api/v1/me/preferences", m.aliceToken, nil, `{"email_receipts":true}`); rec.Code != http.StatusOK {
		t.Fatal(rec.Code)
	}
	if _, on := m.preferences(t, m.aliceToken); on == nil || !*on {
		t.Fatal("not back on")
	}
}

// Only {"email_receipts": true|false} is accepted: nothing changes otherwise.
func TestPreferencesBodiesAreStrict(t *testing.T) {
	m := setupMoney(t)
	for _, body := range []string{
		``,
		`{}`,
		`{"email_receipts":null}`,
		`{"email_receipts":"false"}`,
		`{"email_receipts":0}`,
		`{"email_receipts":false,"email_receipts":true}`,
		`{"Email_Receipts":false}`,
		`{"email_receipts":false,"user_id":"00000000-0000-4000-8000-000000000000"}`,
		`{"email_receipts":false,"security_emails":false}`,
		`[{"email_receipts":false}]`,
		`{"email_receipts":false}{"email_receipts":false}`,
	} {
		rec := m.send(t, http.MethodPut, "/api/v1/me/preferences", m.aliceToken, nil, body)
		if rec.Code != http.StatusBadRequest {
			t.Errorf("%s: %d %s", body, rec.Code, rec.Body)
		}
	}
	if n := m.count(t, `SELECT count(*) FROM users WHERE email_receipts = false`); n != 0 {
		t.Fatalf("a refused body changed %d users", n)
	}
	if rec := m.send(t, http.MethodPut, "/api/v1/me/preferences", "", nil, `{"email_receipts":false}`); rec.Code != http.StatusUnauthorized {
		t.Fatalf("no token = %d", rec.Code)
	}
	if rec := m.send(t, http.MethodPost, "/api/v1/me/preferences", m.aliceToken, nil, `{"email_receipts":false}`); rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST = %d", rec.Code)
	}
}
