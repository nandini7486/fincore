package httpapi_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
	"testing"

	"github.com/nandini7486/fincore/backend/internal/httpapi"
	"github.com/nandini7486/fincore/backend/internal/webhooks"
)

type webhookJSON struct {
	WebhookID string `json:"webhook_id"`
	URL       string `json:"url"`
	Secret    string `json:"secret"`
}

func (m *moneyEnv) createWebhook(t *testing.T, token, url string) webhookJSON {
	t.Helper()
	rec := m.send(t, http.MethodPost, "/api/v1/webhooks", token, nil, fmt.Sprintf(`{"url":%q}`, url))
	if rec.Code != http.StatusCreated {
		t.Fatalf("create webhook %s = %d %s", url, rec.Code, rec.Body)
	}
	var w webhookJSON
	if err := json.Unmarshal(rec.Body.Bytes(), &w); err != nil {
		t.Fatal(err)
	}
	return w
}

func (m *moneyEnv) listWebhooks(t *testing.T, token string) (string, []webhookJSON) {
	t.Helper()
	rec := m.send(t, http.MethodGet, "/api/v1/webhooks", token, nil, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("list webhooks = %d %s", rec.Code, rec.Body)
	}
	var out struct{ Webhooks []webhookJSON }
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	return rec.Body.String(), out.Webhooks
}

// The secret is shown once, on creation; never in the list or the audit log.
func TestWebhookSecretIsShownOnce(t *testing.T) {
	m := setupMoney(t)
	w := m.createWebhook(t, m.aliceToken, "https://merchant.example.com/fincore")
	if !regexp.MustCompile(`^whsec_[A-Za-z0-9_-]{43}$`).MatchString(w.Secret) {
		t.Fatalf("secret %q has the wrong shape", w.Secret)
	}
	if w.URL != "https://merchant.example.com/fincore" {
		t.Fatalf("url = %q", w.URL)
	}
	raw, list := m.listWebhooks(t, m.aliceToken)
	if len(list) != 1 || list[0].WebhookID != w.WebhookID {
		t.Fatalf("list = %+v", list)
	}
	if strings.Contains(raw, w.Secret) || strings.Contains(raw, "secret") {
		t.Fatalf("list shows the secret: %s", raw)
	}
	if n := m.count(t, `SELECT count(*) FROM audit_log WHERE action = 'webhook.create' AND resource_id = $1`, w.WebhookID); n != 1 {
		t.Fatalf("audit rows = %d, want 1", n)
	}
	if n := m.count(t, `SELECT count(*) FROM audit_log WHERE details::text LIKE '%' || $1 || '%'`, w.Secret); n != 0 {
		t.Fatalf("the secret is in the audit log")
	}
	// The user is emailed about it (ADR 0017); the event never holds the secret.
	if n := m.count(t, `SELECT count(*) FROM outbox_events WHERE event_type = 'webhook.created' AND aggregate_id = $1`, w.WebhookID); n != 1 {
		t.Fatalf("webhook.created events = %d, want 1", n)
	}
	if n := m.count(t, `SELECT count(*) FROM outbox_events WHERE payload::text LIKE '%whsec_%'`); n != 0 {
		t.Fatal("a secret is in the outbox")
	}
	// Each endpoint gets its own secret.
	if other := m.createWebhook(t, m.aliceToken, "https://merchant.example.com/fincore"); other.Secret == w.Secret {
		t.Fatal("two endpoints share a secret")
	}
}

// URLs that would let a user aim our worker at our own network, or that
// are malformed, are refused at registration. (The address is checked
// again on connect: see internal/webhooks.)
func TestWebhookURLsThatReachInsideAreRefused(t *testing.T) {
	m := setupMoney(t)
	for _, u := range []string{
		"", "example.com/hook", "//example.com/hook",
		"http://merchant.example.com/hook", // plain http
		"ftp://merchant.example.com/hook", "file:///etc/passwd", "gopher://example.com/", "javascript:alert(1)",
		"https://localhost/hook", "https://LOCALHOST:8080/", "https://api.localhost/", "https://printer.local/",
		"https://metadata.google.internal/computeMetadata/v1/",
		"https://127.0.0.1/", "https://127.1/", "https://10.0.0.5/", "https://172.16.3.4/", "https://192.168.1.1/",
		"https://169.254.169.254/latest/meta-data/", "https://100.64.0.1/", "https://0.0.0.0/", "https://[::1]/",
		"https://[::ffff:127.0.0.1]/", "https://[::ffff:a9fe:a9fe]/", "https://[fd00::1]/", "https://[fe80::1]/",
		"https://[64:ff9b::a00:1]/", "https://[2002:a00:1::]/",
		"https://2130706433/", "https://0x7f000001/", "https://0x7f.1/", "https://017700000001/",
		"https://postgres/", "https://api:8080/healthz", "https://webhook-sink:8080/",
		"https://user:pass@merchant.example.com/", "https://merchant.example.com@10.0.0.5/",
		"https://merchant.example.com/hook#frag", "https://merchant.example.com:0/", "https://merchant.example.com:99999/",
		"https://merchant.example.com/a b", "https://merchant.example.com/é", "https://exämple.com/",
		"https://merchant.example.com/\r\nX-Injected: 1",
		"https://merchant.example.com/" + strings.Repeat("a", 2048),
	} {
		body, _ := json.Marshal(map[string]string{"url": u})
		rec := m.send(t, http.MethodPost, "/api/v1/webhooks", m.aliceToken, nil, string(body))
		if rec.Code != http.StatusBadRequest {
			t.Errorf("%q = %d, want 400: %s", u, rec.Code, rec.Body)
			continue
		}
		if code := decodeError(t, rec).Code; code != "INVALID_WEBHOOK_URL" {
			t.Errorf("%q: code %s", u, code)
		}
	}
	if n := m.count(t, `SELECT count(*) FROM webhook_endpoints`); n != 0 {
		t.Fatalf("%d endpoints stored", n)
	}
	for _, u := range []string{
		"https://merchant.example.com/hook", "https://merchant.example.com:8443/hook?source=fincore",
		"https://8.8.8.8/hook", "https://[2606:4700::1111]/hook", "https://xn--exmple-cua.com/",
	} {
		m.createWebhook(t, m.aliceToken, u)
	}
}

func TestWebhookBodiesAreStrict(t *testing.T) {
	m := setupMoney(t)
	for _, body := range []string{
		``, `[]`, `{"url": 5}`, `{"url":"https://a.example.com/","secret":"whsec_mine"}`,
		`{"URL":"https://a.example.com/"}`, `{"url":"https://a.example.com/","url":"https://10.0.0.5/"}`,
	} {
		rec := m.send(t, http.MethodPost, "/api/v1/webhooks", m.aliceToken, nil, body)
		if body == "" {
			rec = m.send(t, http.MethodPost, "/api/v1/webhooks", m.aliceToken, map[string]string{"Content-Type": "application/json"}, body)
		}
		if rec.Code != http.StatusBadRequest {
			t.Errorf("%s = %d, want 400", body, rec.Code)
		}
	}
	rec := m.send(t, http.MethodPost, "/api/v1/webhooks", m.aliceToken, map[string]string{"Content-Type": "text/plain"}, `{"url":"https://a.example.com/"}`)
	if rec.Code != http.StatusUnsupportedMediaType {
		t.Fatalf("text/plain = %d, want 415", rec.Code)
	}
	if n := m.count(t, `SELECT count(*) FROM webhook_endpoints`); n != 0 {
		t.Fatalf("%d endpoints stored", n)
	}
	if rec := m.send(t, http.MethodGet, "/api/v1/webhooks", "", nil, ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("list without a token = %d", rec.Code)
	}
}

// At most 5 per user, even when requests race.
func TestWebhookLimitHoldsUnderConcurrency(t *testing.T) {
	m := setupMoney(t)
	var wg sync.WaitGroup
	codes := make(chan int, 12)
	for i := range 12 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			rec := m.send(t, http.MethodPost, "/api/v1/webhooks", m.aliceToken, nil, fmt.Sprintf(`{"url":"https://m%d.example.com/"}`, i))
			codes <- rec.Code
		}()
	}
	wg.Wait()
	close(codes)
	got := map[int]int{}
	for c := range codes {
		got[c]++
	}
	if got[http.StatusCreated] != webhooks.MaxEndpointsPerUser || got[http.StatusConflict] != 12-webhooks.MaxEndpointsPerUser {
		t.Fatalf("codes = %v, want 5 created and 7 conflicts", got)
	}
	// Bob's limit is his own.
	m.createWebhook(t, m.bobToken, "https://bob.example.com/")
	// Removing one makes room for one.
	_, list := m.listWebhooks(t, m.aliceToken)
	if rec := m.send(t, http.MethodDelete, "/api/v1/webhooks/"+list[0].WebhookID, m.aliceToken, nil, ""); rec.Code != http.StatusNoContent {
		t.Fatalf("delete = %d", rec.Code)
	}
	m.createWebhook(t, m.aliceToken, "https://again.example.com/")
	rec := m.send(t, http.MethodPost, "/api/v1/webhooks", m.aliceToken, nil, `{"url":"https://one-more.example.com/"}`)
	wantError(t, rec, http.StatusConflict, "WEBHOOK_LIMIT_REACHED")
}

// Removing: only your own, once; pending deliveries stop; another user's
// gets the same 404 as a missing one, and is audited as a denial.
func TestWebhookRemoval(t *testing.T) {
	m := setupMoney(t)
	alice := m.createWebhook(t, m.aliceToken, "https://alice.example.com/")
	bob := m.createWebhook(t, m.bobToken, "https://bob.example.com/")
	// A pending delivery for alice's endpoint.
	m.topUp(t, m.adminToken, m.aliceAcct, "10.00")
	var event string
	if err := m.db.Owner.QueryRow(t.Context(), `SELECT id FROM outbox_events LIMIT 1`).Scan(&event); err != nil {
		t.Fatal(err)
	}
	m.owner(t, fmt.Sprintf(`INSERT INTO webhook_deliveries (endpoint_id, event_id, direction, event_type, body)
		VALUES ('%s', '%s', 'credit', 'topup.succeeded', '{}')`, alice.WebhookID, event))

	for _, id := range []string{bob.WebhookID, "not-a-uuid", "00000000-0000-4000-8000-000000000000"} {
		rec := m.send(t, http.MethodDelete, "/api/v1/webhooks/"+id, m.aliceToken, nil, "")
		wantError(t, rec, http.StatusNotFound, "WEBHOOK_NOT_FOUND")
	}
	if n := m.count(t, `SELECT count(*) FROM audit_log WHERE action = 'authz.denied' AND resource_type = 'webhook' AND resource_id = $1`, bob.WebhookID); n != 1 {
		t.Fatalf("denial audit rows = %d, want 1", n)
	}
	if _, list := m.listWebhooks(t, m.bobToken); len(list) != 1 {
		t.Fatal("bob's webhook was removed")
	}

	if rec := m.send(t, http.MethodDelete, "/api/v1/webhooks/"+alice.WebhookID, m.aliceToken, nil, ""); rec.Code != http.StatusNoContent {
		t.Fatalf("delete = %d %s", rec.Code, rec.Body)
	}
	if _, list := m.listWebhooks(t, m.aliceToken); len(list) != 0 {
		t.Fatalf("list after delete = %+v", list)
	}
	if n := m.count(t, `SELECT count(*) FROM webhook_deliveries WHERE status = 'pending'`); n != 0 {
		t.Fatalf("%d deliveries still pending after removal", n)
	}
	rec := m.send(t, http.MethodDelete, "/api/v1/webhooks/"+alice.WebhookID, m.aliceToken, nil, "")
	wantError(t, rec, http.StatusNotFound, "WEBHOOK_NOT_FOUND")
	if n := m.count(t, `SELECT count(*) FROM audit_log WHERE action = 'webhook.delete' AND resource_id = $1`, alice.WebhookID); n != 1 {
		t.Fatalf("delete audit rows = %d, want 1", n)
	}
}

// WEBHOOK_DEV_HOSTS lets a named local receiver use http; nothing else.
func TestWebhookDevHostsAreExactNames(t *testing.T) {
	m := setupMoney(t)
	m.handler = httpapi.NewRouter(httpapi.Deps{DB: m.db.App, WebhookDevHosts: webhooks.ParseDevHosts("webhook-sink")})
	m.createWebhook(t, m.aliceToken, "http://webhook-sink:8080/hooks")
	for _, u := range []string{"http://postgres:5432/", "http://webhook-sink.evil.example.com/", "http://10.0.0.5/", "https://localhost/"} {
		body, _ := json.Marshal(map[string]string{"url": u})
		if rec := m.send(t, http.MethodPost, "/api/v1/webhooks", m.aliceToken, nil, string(body)); rec.Code != http.StatusBadRequest {
			t.Errorf("%s with dev hosts = %d, want 400", u, rec.Code)
		}
	}
}

// queueDelivery stores a delivery for endpoint (as the worker would, for an
// existing outbox event) with the given status, and returns its ID.
func (m *moneyEnv) queueDelivery(t *testing.T, endpoint, status string) string {
	t.Helper()
	var event, id string
	if err := m.db.Owner.QueryRow(t.Context(), `SELECT id FROM outbox_events ORDER BY created_at LIMIT 1`).Scan(&event); err != nil {
		m.topUp(t, m.adminToken, m.aliceAcct, "1.00")
		if err := m.db.Owner.QueryRow(t.Context(), `SELECT id FROM outbox_events ORDER BY created_at LIMIT 1`).Scan(&event); err != nil {
			t.Fatal(err)
		}
	}
	delivered := "NULL"
	if status == "delivered" {
		delivered = "now()"
	}
	if err := m.db.Owner.QueryRow(t.Context(), `
		INSERT INTO webhook_deliveries (endpoint_id, event_id, direction, event_type, body, status, attempts, last_status_code, last_error, delivered_at)
		VALUES ($1, $2, (ARRAY['debit','credit'])[1 + (SELECT count(*) FROM webhook_deliveries WHERE endpoint_id = $1) % 2],
		        'payment.succeeded', '{"data":{"payment_id":"p-1"}}', $3, 3, 503, 'receiver answered 503', `+delivered+`)
		RETURNING id`, endpoint, event, status).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

type deliveryJSON struct {
	DeliveryID     string  `json:"delivery_id"`
	PaymentID      string  `json:"payment_id"`
	Status         string  `json:"status"`
	Attempts       int     `json:"attempts"`
	LastStatusCode *int    `json:"last_status_code"`
	LastError      *string `json:"last_error"`
	NextAttemptAt  *string `json:"next_attempt_at"`
}

func (m *moneyEnv) deliveries(t *testing.T, token, hook, query string) ([]deliveryJSON, *string) {
	t.Helper()
	rec := m.send(t, http.MethodGet, "/api/v1/webhooks/"+hook+"/deliveries"+query, token, nil, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("deliveries = %d %s", rec.Code, rec.Body)
	}
	var out struct {
		Deliveries []deliveryJSON `json:"deliveries"`
		NextCursor *string        `json:"next_cursor"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	return out.Deliveries, out.NextCursor
}

func TestWebhookDeliveryLogAndResend(t *testing.T) {
	m := setupMoney(t)
	hook := m.createWebhook(t, m.aliceToken, "https://alice.example.com/")
	failed := m.queueDelivery(t, hook.WebhookID, "failed")
	delivered := m.queueDelivery(t, hook.WebhookID, "delivered")
	other := m.createWebhook(t, m.aliceToken, "https://other.example.com/")
	otherDelivery := m.queueDelivery(t, other.WebhookID, "failed")

	list, next := m.deliveries(t, m.aliceToken, hook.WebhookID, "")
	if len(list) != 2 || next != nil || list[0].DeliveryID != delivered || list[1].DeliveryID != failed {
		t.Fatalf("log = %+v", list)
	}
	f := list[1]
	if f.Status != "failed" || f.Attempts != 3 || *f.LastStatusCode != 503 || *f.LastError != "receiver answered 503" || f.PaymentID != "p-1" || f.NextAttemptAt != nil {
		t.Fatalf("failed delivery = %+v", f)
	}
	page1, cur := m.deliveries(t, m.aliceToken, hook.WebhookID, "?limit=1")
	page2, end := m.deliveries(t, m.aliceToken, hook.WebhookID, "?limit=1&cursor="+*cur)
	if len(page1) != 1 || len(page2) != 1 || end != nil || page1[0].DeliveryID == page2[0].DeliveryID {
		t.Fatalf("pages %+v %+v", page1, page2)
	}
	for _, q := range []string{"?limit=0", "?limit=101", "?cursor=tampered", "?limit=1&limit=2"} {
		if rec := m.send(t, http.MethodGet, "/api/v1/webhooks/"+hook.WebhookID+"/deliveries"+q, m.aliceToken, nil, ""); rec.Code != http.StatusBadRequest {
			t.Errorf("%s = %d, want 400", q, rec.Code)
		}
	}

	retry := func(hookID, id string) *httptest.ResponseRecorder {
		return m.send(t, http.MethodPost, "/api/v1/webhooks/"+hookID+"/deliveries/"+id+"/retry", m.aliceToken, nil, "")
	}
	if rec := retry(hook.WebhookID, failed); rec.Code != http.StatusAccepted {
		t.Fatalf("resend = %d %s", rec.Code, rec.Body)
	}
	list, _ = m.deliveries(t, m.aliceToken, hook.WebhookID, "")
	if list[1].Status != "pending" || list[1].NextAttemptAt == nil {
		t.Fatalf("after resend: %+v", list[1])
	}
	wantError(t, retry(hook.WebhookID, failed), http.StatusConflict, "DELIVERY_NOT_FAILED")
	wantError(t, retry(hook.WebhookID, delivered), http.StatusConflict, "DELIVERY_NOT_FAILED")
	wantError(t, retry(hook.WebhookID, otherDelivery), http.StatusNotFound, "DELIVERY_NOT_FOUND")
	wantError(t, retry(hook.WebhookID, "not-a-uuid"), http.StatusNotFound, "DELIVERY_NOT_FOUND")
	wantError(t, retry("not-a-uuid", failed), http.StatusNotFound, "WEBHOOK_NOT_FOUND")
	if n := m.count(t, `SELECT count(*) FROM audit_log WHERE action = 'webhook.retry' AND resource_id = $1`, failed); n != 1 {
		t.Fatalf("resend audit rows = %d, want 1", n)
	}

	// After removal the log is still readable, and nothing can be resent.
	if rec := m.send(t, http.MethodDelete, "/api/v1/webhooks/"+other.WebhookID, m.aliceToken, nil, ""); rec.Code != http.StatusNoContent {
		t.Fatal(rec.Code)
	}
	if list, _ := m.deliveries(t, m.aliceToken, other.WebhookID, ""); len(list) != 1 || list[0].Status != "failed" {
		t.Fatalf("removed endpoint's log: %+v", list)
	}
	wantError(t, retry(other.WebhookID, otherDelivery), http.StatusConflict, "WEBHOOK_REMOVED")
	// Bob sees none of it.
	rec := m.send(t, http.MethodGet, "/api/v1/webhooks/"+hook.WebhookID+"/deliveries", m.bobToken, nil, "")
	wantError(t, rec, http.StatusNotFound, "WEBHOOK_NOT_FOUND")
}

func TestWebhookSecretRotation(t *testing.T) {
	m := setupMoney(t)
	hook := m.createWebhook(t, m.aliceToken, "https://alice.example.com/")
	rec := m.send(t, http.MethodPost, "/api/v1/webhooks/"+hook.WebhookID+"/rotate-secret", m.aliceToken, nil, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("rotate = %d %s", rec.Code, rec.Body)
	}
	var rotated webhookJSON
	if err := json.Unmarshal(rec.Body.Bytes(), &rotated); err != nil {
		t.Fatal(err)
	}
	if rotated.Secret == "" || rotated.Secret == hook.Secret || rotated.WebhookID != hook.WebhookID || rotated.URL != hook.URL {
		t.Fatalf("rotated = %+v", rotated)
	}
	if raw, _ := m.listWebhooks(t, m.aliceToken); strings.Contains(raw, "whsec_") {
		t.Fatal("list shows a secret after rotation")
	}
	if n := m.count(t, `SELECT count(*) FROM audit_log WHERE action = 'webhook.rotate_secret'`); n != 1 {
		t.Fatalf("rotation audit rows = %d", n)
	}
	for _, s := range []string{hook.Secret, rotated.Secret} {
		if n := m.count(t, `SELECT count(*) FROM audit_log WHERE details::text LIKE '%' || $1 || '%'`, s); n != 0 {
			t.Fatal("a secret is in the audit log")
		}
	}
	if n := m.count(t, `SELECT count(*) FROM webhook_endpoints WHERE previous_secret = $1 AND previous_secret_expires_at BETWEEN now() + interval '23 hours' AND now() + interval '25 hours'`, hook.Secret); n != 1 {
		t.Fatal("the old secret is not kept for 24 hours")
	}
	wantError(t, m.send(t, http.MethodPost, "/api/v1/webhooks/"+hook.WebhookID+"/rotate-secret", m.bobToken, nil, ""), http.StatusNotFound, "WEBHOOK_NOT_FOUND")
	if rec := m.send(t, http.MethodDelete, "/api/v1/webhooks/"+hook.WebhookID, m.aliceToken, nil, ""); rec.Code != http.StatusNoContent {
		t.Fatal(rec.Code)
	}
	wantError(t, m.send(t, http.MethodPost, "/api/v1/webhooks/"+hook.WebhookID+"/rotate-secret", m.aliceToken, nil, ""), http.StatusConflict, "WEBHOOK_REMOVED")
	// One email-worthy event, for the one rotation that happened; no secret in it.
	if n := m.count(t, `SELECT count(*) FROM outbox_events WHERE event_type = 'webhook.secret_rotated' AND aggregate_id = $1`, hook.WebhookID); n != 1 {
		t.Fatalf("webhook.secret_rotated events = %d, want 1", n)
	}
	if n := m.count(t, `SELECT count(*) FROM outbox_events WHERE payload::text LIKE '%whsec_%'`); n != 0 {
		t.Fatal("a secret is in the outbox")
	}
}
