package httpapi_test

// Adversarial tests: inputs chosen to break the API rather than to use it.
// Every case asserts two things: the response is a clean 4xx (never a 5xx
// or a 2xx), and no money moved (balances, payments and ledger unchanged).

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

// snapshot is the state that must not change after a rejected request.
type snapshot struct{ payments, ledger, audit int }

func (m *moneyEnv) snap(t *testing.T) snapshot {
	t.Helper()
	return snapshot{
		payments: m.count(t, `SELECT count(*) FROM payments`),
		ledger:   m.count(t, `SELECT count(*) FROM ledger_entries`),
		audit:    m.count(t, `SELECT count(*) FROM audit_log WHERE action NOT IN ('auth.failure', 'request.validation_failed', 'authz.denied', 'idempotency.conflict')`),
	}
}

func (m *moneyEnv) send(t *testing.T, method, path, token string, hdr map[string]string, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	m.handler.ServeHTTP(rec, req)
	return rec
}

// rejected asserts a 4xx with the given error code ("" = any code) and that
// nothing was written.
func (m *moneyEnv) rejected(t *testing.T, rec *httptest.ResponseRecorder, before snapshot, wantStatus int, wantCode string) {
	t.Helper()
	if rec.Code != wantStatus {
		t.Fatalf("status %d, want %d: %s", rec.Code, wantStatus, rec.Body)
	}
	if wantCode != "" {
		if got := decodeError(t, rec).Code; got != wantCode {
			t.Fatalf("code %s, want %s", got, wantCode)
		}
	}
	if after := m.snap(t); after != before {
		t.Fatalf("state changed by a rejected request: before %+v after %+v", before, after)
	}
}

// Request smuggling through JSON: Go's decoder accepts duplicate keys (last
// wins) and matches keys case-insensitively. A proxy or WAF that checks the
// first "amount" would approve a request the API executes with another.
func TestJSONSmugglingIsRejected(t *testing.T) {
	m := setupMoney(t)
	m.topUp(t, m.adminToken, m.aliceAcct, "1000.00")
	A, B := m.aliceAcct, m.bobAcct
	for _, tc := range []struct{ name, body string }{
		{"duplicate amount", fmt.Sprintf(`{"sender_account_id":%q,"receiver_account_id":%q,"amount":"1.00","amount":"900.00","currency":"INR"}`, A, B)},
		{"duplicate receiver", fmt.Sprintf(`{"sender_account_id":%q,"receiver_account_id":%q,"receiver_account_id":%q,"amount":"1.00","currency":"INR"}`, A, B, m.treasury)},
		{"upper-case key", fmt.Sprintf(`{"sender_account_id":%q,"receiver_account_id":%q,"AMOUNT":"1.00","currency":"INR"}`, A, B)},
		{"mixed-case key", fmt.Sprintf(`{"Sender_Account_ID":%q,"receiver_account_id":%q,"amount":"1.00","currency":"INR"}`, A, B)},
		{"case-variant duplicate", fmt.Sprintf(`{"sender_account_id":%q,"receiver_account_id":%q,"amount":"1.00","Amount":"900.00","currency":"INR"}`, A, B)},
		{"trailing brace", fmt.Sprintf(`{"sender_account_id":%q,"receiver_account_id":%q,"amount":"1.00","currency":"INR"}}`, A, B)},
		{"trailing bracket", fmt.Sprintf(`{"sender_account_id":%q,"receiver_account_id":%q,"amount":"1.00","currency":"INR"}]`, A, B)},
		{"second object", fmt.Sprintf(`{"sender_account_id":%q,"receiver_account_id":%q,"amount":"1.00","currency":"INR"}{}`, A, B)},
		{"trailing garbage", fmt.Sprintf(`{"sender_account_id":%q,"receiver_account_id":%q,"amount":"1.00","currency":"INR"} x`, A, B)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := m.snap(t)
			rec := m.moneyPost(t, "/api/v1/payments", m.aliceToken, newKey(), tc.body)
			m.rejected(t, rec, before, http.StatusBadRequest, "INVALID_REQUEST")
		})
	}
	if got := m.balance(t, m.aliceToken, m.aliceAcct); got != "1000.00" {
		t.Fatalf("alice balance %s after smuggling attempts, want 1000.00", got)
	}
}

// Wrong JSON shapes and types never reach the money code.
func TestMalformedBodies(t *testing.T) {
	m := setupMoney(t)
	m.topUp(t, m.adminToken, m.aliceAcct, "1000.00")
	A, B := m.aliceAcct, m.bobAcct
	body := func(amount string) string {
		return fmt.Sprintf(`{"sender_account_id":%q,"receiver_account_id":%q,"amount":%s,"currency":"INR"}`, A, B, amount)
	}
	for _, tc := range []struct{ name, body, code string }{
		{"empty body", ``, ""},
		{"null body", `null`, ""},
		{"array", `[]`, ""},
		{"string", `"hello"`, ""},
		{"number", `42`, ""},
		{"amount as number", body(`100`), ""},
		{"amount as float", body(`1.5`), ""},
		{"amount null", body(`null`), ""},
		{"amount object", body(`{"value":"1.00"}`), ""},
		{"amount array", body(`["1.00"]`), ""},
		{"amount bool", body(`true`), ""},
		{"ids null", fmt.Sprintf(`{"sender_account_id":null,"receiver_account_id":null,"amount":"1.00","currency":"INR"}`), ""},
		{"invalid utf-8", "{\"sender_account_id\":\"" + A + "\",\"receiver_account_id\":\"" + B + "\",\"amount\":\"1.00\",\"currency\":\"IN\xffR\"}", ""},
		{"truncated", body(`"1.00"`)[:40], ""},
		{"client-chosen status", fmt.Sprintf(`{"sender_account_id":%q,"receiver_account_id":%q,"amount":"1.00","currency":"INR","status":"SUCCESS"}`, A, B), "INVALID_REQUEST"},
		{"client-chosen payment id", fmt.Sprintf(`{"payment_id":"00000000-0000-4000-8000-000000000001","sender_account_id":%q,"receiver_account_id":%q,"amount":"1.00","currency":"INR"}`, A, B), "INVALID_REQUEST"},
		{"deep nesting", fmt.Sprintf(`{"x":%s1%s,"sender_account_id":%q}`, strings.Repeat("[", 10000), strings.Repeat("]", 10000), A), ""},
		{"oversized body", fmt.Sprintf(`{"sender_account_id":%q,"receiver_account_id":%q,"amount":"1.00","currency":"INR","pad":"%s"}`, A, B, strings.Repeat("a", 64<<10)), ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := m.snap(t)
			rec := m.moneyPost(t, "/api/v1/payments", m.aliceToken, newKey(), tc.body)
			if rec.Code < 400 || rec.Code >= 500 {
				t.Fatalf("status %d, want 4xx: %s", rec.Code, rec.Body)
			}
			m.rejected(t, rec, before, rec.Code, tc.code)
		})
	}
}

// Amount strings an attacker or a buggy client might send. Each must be
// rejected as INVALID_AMOUNT with nothing written.
func TestHostileAmounts(t *testing.T) {
	m := setupMoney(t)
	m.topUp(t, m.adminToken, m.aliceAcct, "1000.00")
	for _, amt := range []string{
		"0", "0.00", "0.0", "-1.00", "-0.01", "+1.00", " 1.00", "1.00 ", "1.", ".50", "1.000", "1.005",
		"01.00", "00", "1e2", "1E2", "0x10", "1_000.00", "1,000.00", "NaN", "Infinity", "-Infinity",
		"१.००", "１.００", "1\u00a0000", "10000000.01", "99999999999999999999.00",
		strings.Repeat("9", 400), "",
	} {
		t.Run(fmt.Sprintf("%q", amt), func(t *testing.T) {
			before := m.snap(t)
			rec := m.moneyPost(t, "/api/v1/payments", m.aliceToken, newKey(), payBody(m.aliceAcct, m.bobAcct, amt))
			m.rejected(t, rec, before, http.StatusBadRequest, "INVALID_AMOUNT")
		})
	}
	// A NUL sent as a valid JSON escape reaches the parser as a real NUL
	// byte and must still be rejected as an amount. (payBody's %q would
	// produce Go's \x00, which is not JSON, so this body is built by hand.)
	t.Run("json-escaped NUL", func(t *testing.T) {
		before := m.snap(t)
		body := fmt.Sprintf(`{"sender_account_id":%q,"receiver_account_id":%q,"amount":"1.00\u0000","currency":"INR"}`, m.aliceAcct, m.bobAcct)
		m.rejected(t, m.moneyPost(t, "/api/v1/payments", m.aliceToken, newKey(), body), before, http.StatusBadRequest, "INVALID_AMOUNT")
	})
	// The boundary itself is accepted by validation (then fails on funds).
	rec := m.moneyPost(t, "/api/v1/payments", m.aliceToken, newKey(), payBody(m.aliceAcct, m.bobAcct, "10000000.00"))
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("max amount: %d %s, want 422 INSUFFICIENT_FUNDS", rec.Code, rec.Body)
	}
}

// Path IDs in every shape: none may reach SQL as anything but a valid UUID,
// and none may reveal whether an account exists.
func TestHostileIDsInPaths(t *testing.T) {
	m := setupMoney(t)
	upper := strings.ToUpper(m.aliceAcct)
	for _, tc := range []struct{ name, path string }{
		{"not a uuid", "/api/v1/accounts/abc"},
		{"sql", "/api/v1/accounts/1%27%20OR%20%271%27=%271"},
		{"braced uuid", "/api/v1/accounts/%7B" + m.aliceAcct + "%7D"},
		{"urn", "/api/v1/accounts/urn:uuid:" + m.aliceAcct},
		{"nul byte", "/api/v1/accounts/" + m.aliceAcct + "%00"},
		{"trailing slash", "/api/v1/accounts/" + m.aliceAcct + "/"},
		{"double slash", "/api/v1//accounts/" + m.aliceAcct},
		{"dot segments", "/api/v1/accounts/../accounts/" + m.aliceAcct},
		{"long", "/api/v1/accounts/" + strings.Repeat("a", 8000)},
		{"nil uuid", "/api/v1/accounts/00000000-0000-0000-0000-000000000000"},
		{"treasury", "/api/v1/accounts/" + m.treasury},
		{"other user's", "/api/v1/accounts/" + m.bobAcct},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := m.do(t, http.MethodGet, tc.path, m.aliceToken, nil)
			if rec.Code != http.StatusNotFound {
				t.Fatalf("GET %s = %d, want 404: %s", tc.path, rec.Code, rec.Body)
			}
		})
	}
	// An upper-case spelling of your own account is the same UUID: it must
	// either work or be a uniform 404, never a 500.
	if rec := m.do(t, http.MethodGet, "/api/v1/accounts/"+upper, m.aliceToken, nil); rec.Code != http.StatusOK && rec.Code != http.StatusNotFound {
		t.Fatalf("upper-case own account = %d %s", rec.Code, rec.Body)
	}
}

// Money may never enter or leave the treasury through the user endpoints,
// and the treasury cannot top itself up.
func TestTreasuryIsNotReachable(t *testing.T) {
	m := setupMoney(t)
	m.topUp(t, m.adminToken, m.aliceAcct, "100.00")
	for _, tc := range []struct {
		name, path, token, body string
	}{
		{"pay to the treasury", "/api/v1/payments", m.aliceToken, payBody(m.aliceAcct, m.treasury, "1.00")},
		{"pay from the treasury", "/api/v1/payments", m.aliceToken, payBody(m.treasury, m.aliceAcct, "1.00")},
		{"admin pays from the treasury", "/api/v1/payments", m.adminToken, payBody(m.treasury, m.aliceAcct, "1.00")},
		{"admin tops up the treasury", "/api/v1/accounts/" + m.treasury + "/topups", m.adminToken, topUpBody("1.00")},
		{"pay to yourself", "/api/v1/payments", m.aliceToken, payBody(m.aliceAcct, m.aliceAcct, "1.00")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := m.snap(t)
			rec := m.moneyPost(t, tc.path, tc.token, newKey(), tc.body)
			if rec.Code < 400 || rec.Code >= 500 {
				t.Fatalf("status %d, want 4xx: %s", rec.Code, rec.Body)
			}
			if after := m.snap(t); after.ledger != before.ledger {
				t.Fatalf("ledger changed: %+v -> %+v", before, after)
			}
		})
	}
	if got := m.balance(t, m.aliceToken, m.aliceAcct); got != "100.00" {
		t.Fatalf("alice = %s, want 100.00", got)
	}
}

// Idempotency keys in hostile shapes: each is rejected or treated as an
// opaque, exact value; never a 500, never matched loosely.
func TestHostileIdempotencyKeys(t *testing.T) {
	m := setupMoney(t)
	m.topUp(t, m.adminToken, m.aliceAcct, "100.00")
	for _, key := range []string{
		strings.Repeat("k", 300), "key with spaces", "ключ", "key\u0000nul", "key\ttab", "' OR 1=1 --",
	} {
		t.Run(fmt.Sprintf("%.20q", key), func(t *testing.T) {
			before := m.snap(t)
			rec := m.moneyPost(t, "/api/v1/payments", m.aliceToken, key, payBody(m.aliceAcct, m.bobAcct, "1.00"))
			m.rejected(t, rec, before, http.StatusBadRequest, "INVALID_IDEMPOTENCY_KEY")
		})
	}
}

// Credentials in unusual places and shapes.
func TestHostileCredentials(t *testing.T) {
	m := setupMoney(t)
	for _, tc := range []struct {
		name string
		hdr  map[string]string
		path string
	}{
		{"token in query string", nil, "/api/v1/me?access_token=" + m.aliceToken},
		{"basic scheme", map[string]string{"Authorization": "Basic " + m.aliceToken}, "/api/v1/me"},
		{"no scheme", map[string]string{"Authorization": m.aliceToken}, "/api/v1/me"},
		{"empty bearer", map[string]string{"Authorization": "Bearer "}, "/api/v1/me"},
		{"token with nul", map[string]string{"Authorization": "Bearer " + m.aliceToken + "\x00"}, "/api/v1/me"},
		{"truncated token", map[string]string{"Authorization": "Bearer " + m.aliceToken[:len(m.aliceToken)-1]}, "/api/v1/me"},
		{"token plus extra", map[string]string{"Authorization": "Bearer " + m.aliceToken + "x"}, "/api/v1/me"},
		{"huge token", map[string]string{"Authorization": "Bearer " + strings.Repeat("a", 6000)}, "/api/v1/me"},
		{"token as cookie", map[string]string{"Cookie": "token=" + m.aliceToken}, "/api/v1/me"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := m.send(t, http.MethodGet, tc.path, "", tc.hdr, "")
			if rec.Code != http.StatusUnauthorized {
				t.Fatalf("status %d, want 401: %s", rec.Code, rec.Body)
			}
		})
	}
	// Two Authorization headers, one valid: ambiguous, so refuse.
	req := httptest.NewRequest(http.MethodGet, "/api/v1/me", nil)
	req.Header.Add("Authorization", "Bearer fct_forged")
	req.Header.Add("Authorization", "Bearer "+m.aliceToken)
	rec := httptest.NewRecorder()
	m.handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("two Authorization headers = %d, want 401", rec.Code)
	}
}

// Pagination parameters in hostile shapes. An empty ?cursor= means "first
// page" by design, so it is not listed.
func TestHostilePagination(t *testing.T) {
	m := setupMoney(t)
	m.topUp(t, m.adminToken, m.aliceAcct, "100.00")
	base := "/api/v1/accounts/" + m.aliceAcct + "/payments"
	for _, q := range []string{
		"?limit=-1", "?limit=0", "?limit=101", "?limit=1e1", "?limit=%205", "?limit=99999999999999999999",
		"?limit=5&limit=500", "?cursor=a&cursor=b", "?limit=0x10", "?cursor=%00", "?cursor=" + strings.Repeat("A", 5000),
		"?cursor=eyJ0IjoiOTk5OTktMDEtMDFUMDA6MDA6MDBaIiwiaSI6Ingi" + "fQ", // {"t":"99999-01-01T00:00:00Z","i":"x"}
	} {
		t.Run(q, func(t *testing.T) {
			for _, path := range []string{base + q, "/api/v1/notifications" + q} {
				rec := m.do(t, http.MethodGet, path, m.aliceToken, nil)
				if rec.Code != http.StatusBadRequest {
					t.Fatalf("GET %s = %d, want 400: %s", path, rec.Code, rec.Body)
				}
			}
		})
	}
}

// A credit that would overflow BIGINT must fail atomically: no wrap-around
// to a negative balance, no half-written ledger. Unreachable in practice
// (₹9.2e16), so the balance is planted directly.
func TestBalanceOverflowFailsAtomically(t *testing.T) {
	m := setupMoney(t)
	m.topUp(t, m.adminToken, m.aliceAcct, "100.00")
	const nearMax = "9223372036854775000" // 807 paise below the int64 maximum
	m.owner(t, `UPDATE accounts SET balance = `+nearMax+` WHERE id = '`+m.bobAcct+`'`)
	before := m.snap(t)

	for _, tc := range []struct{ name, path, token, body string }{
		{"transfer into a near-max balance", "/api/v1/payments", m.aliceToken, payBody(m.aliceAcct, m.bobAcct, "50.00")},
		{"top-up into a near-max balance", "/api/v1/accounts/" + m.bobAcct + "/topups", m.adminToken, topUpBody("50.00")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := m.moneyPost(t, tc.path, tc.token, newKey(), tc.body)
			if rec.Code < 400 {
				t.Fatalf("status %d: an overflowing credit succeeded: %s", rec.Code, rec.Body)
			}
			if after := m.snap(t); after.ledger != before.ledger {
				t.Fatalf("ledger changed: %+v -> %+v", before, after)
			}
			var bob string
			if err := m.db.Owner.QueryRow(context.Background(), `SELECT balance::text FROM accounts WHERE id = $1`, m.bobAcct).Scan(&bob); err != nil {
				t.Fatal(err)
			}
			if bob != nearMax {
				t.Fatalf("bob's balance changed to %s", bob)
			}
			t.Logf("rejected with %d %s", rec.Code, rec.Body)
		})
	}
	if got := m.balance(t, m.aliceToken, m.aliceAcct); got != "100.00" {
		t.Fatalf("alice = %s, want 100.00 (nothing debited)", got)
	}
}

// Known limitation (rate limiting is Phase 7): every unauthenticated request
// writes an auth.failure row to the append-only audit log. This pins the
// cost to exactly one row per request and nothing anywhere else, so the
// amplification is bounded and a regression (e.g. two rows, or a write to
// another table) is caught.
func TestUnauthenticatedRequestCostIsBounded(t *testing.T) {
	m := setupMoney(t)
	tables := []string{"users", "accounts", "payments", "ledger_entries", "idempotency_records", "outbox_events", "notifications"}
	countAll := func() (rows map[string]int, audit int) {
		rows = map[string]int{}
		for _, tbl := range tables {
			rows[tbl] = m.count(t, `SELECT count(*) FROM `+tbl)
		}
		return rows, m.count(t, `SELECT count(*) FROM audit_log`)
	}
	beforeRows, beforeAudit := countAll()
	const n = 50
	for i := 0; i < n; i++ {
		rec := m.moneyPost(t, "/api/v1/payments", "fct_forged", newKey(), payBody(m.aliceAcct, m.bobAcct, "1.00"))
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("forged token = %d", rec.Code)
		}
	}
	afterRows, afterAudit := countAll()
	if afterAudit-beforeAudit != n {
		t.Fatalf("%d unauthenticated requests wrote %d audit rows, want exactly %d", n, afterAudit-beforeAudit, n)
	}
	for _, tbl := range tables {
		if afterRows[tbl] != beforeRows[tbl] {
			t.Fatalf("unauthenticated requests wrote to %s (%d -> %d)", tbl, beforeRows[tbl], afterRows[tbl])
		}
	}
}

// Two individually valid cursors in one request are still ambiguous.
func TestRepeatedValidCursorIsRejected(t *testing.T) {
	m := setupMoney(t)
	for i := 0; i < 3; i++ {
		m.topUp(t, m.adminToken, m.aliceAcct, "1.00")
	}
	_, page, _ := m.history(t, m.aliceToken, m.aliceAcct, "?limit=1")
	if page.NextCursor == nil {
		t.Fatal("expected a next_cursor")
	}
	c := url.QueryEscape(*page.NextCursor)
	if code, _, _ := m.history(t, m.aliceToken, m.aliceAcct, "?cursor="+c); code != http.StatusOK {
		t.Fatalf("a single valid cursor = %d, want 200", code)
	}
	if code, _, errCode := m.history(t, m.aliceToken, m.aliceAcct, "?cursor="+c+"&cursor="+c); code != http.StatusBadRequest || errCode != "INVALID_CURSOR" {
		t.Fatalf("repeated valid cursor = %d %s, want 400 INVALID_CURSOR", code, errCode)
	}
}
