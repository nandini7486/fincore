package webhooks_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nandini7486/fincore/backend/internal/accounts"
	"github.com/nandini7486/fincore/backend/internal/auth"
	"github.com/nandini7486/fincore/backend/internal/email"
	"github.com/nandini7486/fincore/backend/internal/notifications"
	"github.com/nandini7486/fincore/backend/internal/outbox"
	"github.com/nandini7486/fincore/backend/internal/payments"
	"github.com/nandini7486/fincore/backend/internal/platform/db"
	"github.com/nandini7486/fincore/backend/internal/testutil/testdb"
	"github.com/nandini7486/fincore/backend/internal/users"
	"github.com/nandini7486/fincore/backend/internal/webhooks"
)

// received is one request a receiver got.
type received struct {
	id, signature string
	body          []byte
}

// receiver is a merchant's webhook endpoint. answer decides the status.
type receiver struct {
	*httptest.Server
	mu     sync.Mutex
	got    []received
	answer func(n int) int // n: 1-based request count
}

func newReceiver(t *testing.T, answer func(n int) int) *receiver {
	r := &receiver{answer: answer}
	r.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		body, _ := io.ReadAll(req.Body)
		r.mu.Lock()
		r.got = append(r.got, received{req.Header.Get(webhooks.IDHeader), req.Header.Get(webhooks.SignatureHeader), body})
		n := len(r.got)
		r.mu.Unlock()
		status := http.StatusOK
		if r.answer != nil {
			status = r.answer(n)
		}
		w.WriteHeader(status)
		_, _ = w.Write([]byte("receiver says: secret-internal-detail"))
	}))
	t.Cleanup(r.Close)
	return r
}

func (r *receiver) requests() []received {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]received(nil), r.got...)
}

type fixture struct {
	db                            *testdb.DB
	admin, alice, bob, carol      string // user IDs
	aliceAcct, bobAcct, carolAcct string
	sender                        *webhooks.Sender
	worker                        *outbox.Worker
}

func setup(t *testing.T) *fixture {
	t.Helper()
	tdb := testdb.New(t)
	ctx := context.Background()
	f := &fixture{db: tdb}
	user := func(name, email string, role auth.Role) string {
		var id auth.Identity
		if err := db.WithTx(ctx, tdb.Owner, func(tx pgx.Tx) error {
			var err error
			id, _, err = users.Create(ctx, tx, users.NewUser{Name: name, Email: email, Role: role})
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return id.UserID
	}
	acct := func(owner string) string {
		var a accounts.Account
		if err := db.WithTx(ctx, tdb.App, func(tx pgx.Tx) error {
			var err error
			a, err = accounts.Create(ctx, tx, owner, "")
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return a.ID
	}
	f.admin = user("Admin", "admin@example.com", auth.RoleAdmin)
	f.alice, f.bob, f.carol = user("Alice", "alice@example.com", auth.RoleUser), user("Bob", "bob@example.com", auth.RoleUser), user("Carol", "carol@example.com", auth.RoleUser)
	f.aliceAcct, f.bobAcct, f.carolAcct = acct(f.alice), acct(f.bob), acct(f.carol)
	// As cmd/worker with email off: the security events are acknowledged.
	f.worker = &outbox.Worker{DB: tdb.App, Handlers: outbox.Combine(notifications.Handlers(), webhooks.Handlers(), email.Handlers(false))}
	f.sender = &webhooks.Sender{DB: tdb.App, Client: webhooks.NewClient(webhooks.DevHosts{"127.0.0.1": true})}
	return f
}

// register stores an endpoint as the API would (URL validation is tested
// separately; receivers here are on 127.0.0.1, a dev host).
func (f *fixture) register(t *testing.T, user, url string) webhooks.Endpoint {
	t.Helper()
	var e webhooks.Endpoint
	if err := db.WithTx(context.Background(), f.db.App, func(tx pgx.Tx) error {
		var err error
		e, err = webhooks.Create(context.Background(), tx, user, url)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return e
}

func (f *fixture) topUp(t *testing.T, acct string, minor int64) payments.Payment {
	return f.pay(t, payments.CreateTopUp, payments.Request{ReceiverID: acct, Amount: minor, Currency: "INR", InitiatedBy: f.admin})
}

func (f *fixture) transfer(t *testing.T, from, to, by string, minor int64) payments.Payment {
	return f.pay(t, payments.CreateTransfer, payments.Request{SenderID: from, ReceiverID: to, Amount: minor, Currency: "INR", InitiatedBy: by})
}

func (f *fixture) pay(t *testing.T, fn func(context.Context, pgx.Tx, payments.Request) (payments.Payment, error), r payments.Request) payments.Payment {
	t.Helper()
	var p payments.Payment
	if err := db.WithTx(context.Background(), f.db.App, func(tx pgx.Tx) error {
		var err error
		p, err = fn(context.Background(), tx, r)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.worker.Drain(context.Background()); err != nil {
		t.Fatal(err)
	}
	return p
}

// sendAll attempts every due delivery once.
func (f *fixture) sendAll(t *testing.T) {
	t.Helper()
	for range 1000 {
		found, err := f.sender.ProcessOne(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if !found {
			return
		}
	}
	t.Fatal("deliveries are still due after 1000 attempts: retries are not backing off")
}

func (f *fixture) count(t *testing.T, sql string, args ...any) int {
	t.Helper()
	var n int
	if err := f.db.Owner.QueryRow(context.Background(), sql, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func (f *fixture) owner(t *testing.T, sql string, args ...any) {
	t.Helper()
	if _, err := f.db.Owner.Exec(context.Background(), sql, args...); err != nil {
		t.Fatal(err)
	}
}

func decode(t *testing.T, body []byte) webhooks.Message {
	t.Helper()
	var m webhooks.Message
	dec := json.NewDecoder(strings.NewReader(string(body)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&m); err != nil {
		t.Fatalf("body %s: %v", body, err)
	}
	return m
}

// A transfer reaches the sender's endpoint as a debit and the receiver's as
// a credit, each signed with that endpoint's secret, each carrying only
// what its recipient may see.
func TestTransferIsDeliveredToBothPartiesSigned(t *testing.T) {
	f := setup(t)
	aliceRx, bobRx, carolRx := newReceiver(t, nil), newReceiver(t, nil), newReceiver(t, nil)
	aliceEP := f.register(t, f.alice, aliceRx.URL+"/hooks")
	bobEP := f.register(t, f.bob, bobRx.URL+"/hooks")
	f.register(t, f.carol, carolRx.URL+"/hooks")
	f.topUp(t, f.aliceAcct, 100_000)
	aliceRx.mu.Lock()
	aliceRx.got = nil // the top-up's credit, checked in its own test
	aliceRx.mu.Unlock()
	f.sendAll(t)
	aliceRx.mu.Lock()
	aliceRx.got = nil
	aliceRx.mu.Unlock()

	p := f.transfer(t, f.aliceAcct, f.bobAcct, f.alice, 2_500)
	f.sendAll(t)

	for _, c := range []struct {
		rx        *receiver
		ep        webhooks.Endpoint
		direction string
		account   string
		other     string
	}{
		{aliceRx, aliceEP, "debit", f.aliceAcct, f.bobAcct},
		{bobRx, bobEP, "credit", f.bobAcct, f.aliceAcct},
	} {
		got := c.rx.requests()
		if len(got) != 1 {
			t.Fatalf("%s: %d requests, want 1", c.direction, len(got))
		}
		r := got[0]
		if !webhooks.Verify(c.ep.Secret, r.signature, r.body, time.Now()) {
			t.Errorf("%s: signature does not verify with the endpoint's secret", c.direction)
		}
		m := decode(t, r.body)
		if m.ID != r.id || m.Type != "payment.succeeded" || m.Data.PaymentID != p.ID || m.Data.Direction != c.direction ||
			m.Data.AccountID != c.account || m.Data.CounterpartyAccountID == nil || *m.Data.CounterpartyAccountID != c.other ||
			m.Data.Amount != "25.00" || m.Data.Currency != "INR" || m.Data.PaymentType != "TRANSFER" {
			t.Errorf("%s: message %+v", c.direction, m)
		}
		for _, leak := range []string{"balance", "Alice", "Bob", "alice@", "bob@", f.alice, f.bob} {
			if strings.Contains(string(r.body), leak) {
				t.Errorf("%s: body contains %q: %s", c.direction, leak, r.body)
			}
		}
	}
	if n := len(carolRx.requests()); n != 0 {
		t.Fatalf("carol, not a party, got %d webhooks", n)
	}
	if n := f.count(t, `SELECT count(*) FROM webhook_deliveries WHERE status <> 'delivered'`); n != 0 {
		t.Fatalf("%d deliveries not delivered", n)
	}
	// The in-app notification still happens alongside.
	if n := f.count(t, `SELECT count(*) FROM notifications WHERE user_id = $1`, f.bob); n != 1 {
		t.Fatalf("bob's notifications = %d", n)
	}
}

func TestTopUpGoesToTheReceiverOnly(t *testing.T) {
	f := setup(t)
	rx := newReceiver(t, nil)
	f.register(t, f.alice, rx.URL)
	f.topUp(t, f.aliceAcct, 5_000)
	f.sendAll(t)
	got := rx.requests()
	if len(got) != 1 {
		t.Fatalf("%d requests", len(got))
	}
	m := decode(t, got[0].body)
	if m.Type != "topup.succeeded" || m.Data.Direction != "credit" || m.Data.CounterpartyAccountID != nil || m.Data.Amount != "50.00" {
		t.Fatalf("message %+v", m)
	}
	if strings.Contains(string(got[0].body), "TREASURY") {
		t.Fatal("the treasury is named")
	}
}

// The outbox is at-least-once: an event handled again queues nothing new.
func TestRedeliveredEventQueuesNoMoreWebhooks(t *testing.T) {
	f := setup(t)
	f.register(t, f.alice, newReceiver(t, nil).URL)
	f.register(t, f.bob, newReceiver(t, nil).URL)
	f.topUp(t, f.aliceAcct, 10_000)
	f.transfer(t, f.aliceAcct, f.bobAcct, f.alice, 100)
	before := f.count(t, `SELECT count(*) FROM webhook_deliveries`)
	if before != 3 {
		t.Fatalf("deliveries = %d, want 3 (top-up credit; transfer debit and credit)", before)
	}
	// Two money events and two webhook.created (ADR 0017).
	events := f.count(t, `SELECT count(*) FROM outbox_events`)
	if events != 4 {
		t.Fatalf("outbox events = %d, want 4", events)
	}
	f.owner(t, `UPDATE outbox_events SET processed_at = NULL`)
	if n, err := f.worker.Drain(context.Background()); err != nil || n != events {
		t.Fatalf("redrain = %d, %v", n, err)
	}
	if after := f.count(t, `SELECT count(*) FROM webhook_deliveries`); after != before {
		t.Fatalf("deliveries %d -> %d after redelivery", before, after)
	}
	if n := f.count(t, `SELECT count(*) FROM outbox_events WHERE processed_at IS NULL OR last_error IS NOT NULL`); n != 0 {
		t.Fatalf("%d redelivered events failed instead of being handled", n)
	}
}

// Every attempt of one delivery sends the same id and body; the signature
// is fresh each time.
func TestRetriesSendTheSameMessage(t *testing.T) {
	f := setup(t)
	rx := newReceiver(t, func(n int) int {
		if n < 3 {
			return http.StatusServiceUnavailable
		}
		return http.StatusNoContent
	})
	ep := f.register(t, f.alice, rx.URL)
	f.topUp(t, f.aliceAcct, 100)
	for range 3 {
		f.sendAll(t)
		f.owner(t, `UPDATE webhook_deliveries SET next_attempt_at = now()`)
	}
	got := rx.requests()
	if len(got) != 3 {
		t.Fatalf("%d requests, want 3", len(got))
	}
	for i, r := range got {
		if r.id != got[0].id || string(r.body) != string(got[0].body) {
			t.Errorf("attempt %d differs from the first", i+1)
		}
		if !webhooks.Verify(ep.Secret, r.signature, r.body, time.Now()) {
			t.Errorf("attempt %d signature invalid", i+1)
		}
	}
	var status string
	var attempts, code int
	if err := f.db.Owner.QueryRow(context.Background(),
		`SELECT status, attempts, last_status_code FROM webhook_deliveries`).Scan(&status, &attempts, &code); err != nil {
		t.Fatal(err)
	}
	if status != "delivered" || attempts != 3 || code != 204 {
		t.Fatalf("status %s attempts %d code %d", status, attempts, code)
	}
}

// A failing receiver is retried with backoff, never sooner, and given up
// after GiveUpAfter. Its answers are never stored.
func TestFailuresBackOffThenGiveUp(t *testing.T) {
	f := setup(t)
	rx := newReceiver(t, func(int) int { return http.StatusInternalServerError })
	f.register(t, f.alice, rx.URL)
	f.topUp(t, f.aliceAcct, 100)

	f.sendAll(t)
	f.sendAll(t) // not due yet: nothing is sent
	if n := len(rx.requests()); n != 1 {
		t.Fatalf("%d requests before the backoff ended", n)
	}
	var status, lastErr string
	var code int
	var wait float64
	if err := f.db.Owner.QueryRow(context.Background(), `
		SELECT status, last_status_code, last_error, extract(epoch FROM next_attempt_at - now())
		FROM webhook_deliveries`).Scan(&status, &code, &lastErr, &wait); err != nil {
		t.Fatal(err)
	}
	if status != "pending" || code != 500 || wait < 25 || wait > 31 {
		t.Fatalf("after one failure: %s %d, next in %.0fs (want ~30s)", status, code, wait)
	}
	if strings.Contains(lastErr, "secret-internal-detail") {
		t.Fatal("the receiver's answer was stored")
	}
	if n := f.count(t, `SELECT count(*) FROM audit_log WHERE details::text LIKE '%secret-internal-detail%'`); n != 0 {
		t.Fatal("the receiver's answer was stored in the audit log")
	}

	// 24 hours later, the next failure is the last.
	f.owner(t, `UPDATE webhook_deliveries SET window_start = now() - interval '24 hours', next_attempt_at = now()`)
	f.sendAll(t)
	if n := f.count(t, `SELECT count(*) FROM webhook_deliveries WHERE status = 'failed'`); n != 1 {
		t.Fatal("not given up after 24 hours")
	}
	f.owner(t, `UPDATE webhook_deliveries SET next_attempt_at = now()`)
	f.sendAll(t)
	if n := len(rx.requests()); n != 2 {
		t.Fatalf("%d requests; a failed delivery was sent again", n)
	}
}

// An endpoint that passed registration but now points inside (DNS
// rebinding; here a URL written straight into the table) is refused on
// connect, and the delivery is retried like any failure, never sent.
func TestDeliveryToAPrivateAddressIsRefusedOnConnect(t *testing.T) {
	f := setup(t)
	rx := newReceiver(t, nil)
	f.sender.Client = webhooks.NewClient(nil) // production: no dev hosts
	port := rx.URL[strings.LastIndex(rx.URL, ":"):]
	f.register(t, f.alice, "https://merchant.example.com/")
	f.owner(t, `UPDATE webhook_endpoints SET url = $1`, "http://localhost"+port+"/")
	f.topUp(t, f.aliceAcct, 100)
	f.sendAll(t)
	if n := len(rx.requests()); n != 0 {
		t.Fatalf("the internal receiver was reached %d times", n)
	}
	var lastErr string
	if err := f.db.Owner.QueryRow(context.Background(), `SELECT last_error FROM webhook_deliveries`).Scan(&lastErr); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(lastErr, "not allowed") {
		t.Fatalf("last_error = %q", lastErr)
	}
}

// A slow receiver costs one timeout, not a stuck sender; the delivery is
// retried.
func TestSlowReceiverTimesOut(t *testing.T) {
	f := setup(t)
	release := make(chan struct{})
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	defer slow.Close()
	defer close(release)
	f.sender.Client.Timeout = 300 * time.Millisecond
	f.register(t, f.alice, slow.URL)
	f.topUp(t, f.aliceAcct, 100)
	start := time.Now()
	f.sendAll(t)
	if d := time.Since(start); d > 3*time.Second {
		t.Fatalf("sending took %v", d)
	}
	if n := f.count(t, `SELECT count(*) FROM webhook_deliveries WHERE status = 'pending' AND attempts = 1 AND last_error IS NOT NULL`); n != 1 {
		t.Fatal("timeout not recorded as a failed attempt")
	}
}

// A sender that stops mid-request (shutdown, crash) leaves the delivery
// claimed until the lease ends; then it is sent. Nothing is lost.
func TestInterruptedSendIsRetriedAfterTheLease(t *testing.T) {
	f := setup(t)
	started := make(chan struct{}, 1)
	var calls atomic.Int32
	rx := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body) // the server notices a disconnect only after the body is read
		if calls.Add(1) == 1 {
			started <- struct{}{}
			<-r.Context().Done() // hang until the sender gives up
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer rx.Close()
	f.register(t, f.alice, rx.URL)
	f.topUp(t, f.aliceAcct, 100)

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = f.sender.ProcessOne(ctx)
	}()
	<-started
	cancel()
	<-done
	// Claimed: another sender does not take it during the lease.
	f.sendAll(t)
	if calls.Load() != 1 {
		t.Fatalf("sent %d times during the lease", calls.Load())
	}
	if n := f.count(t, `SELECT count(*) FROM webhook_deliveries WHERE status = 'pending' AND next_attempt_at > now() + interval '50 seconds'`); n != 1 {
		t.Fatal("the interrupted delivery is not leased")
	}
	f.owner(t, `UPDATE webhook_deliveries SET next_attempt_at = now()`) // the lease ends
	f.sendAll(t)
	if n := f.count(t, `SELECT count(*) FROM webhook_deliveries WHERE status = 'delivered'`); n != 1 {
		t.Fatal("not delivered after the lease")
	}
}

// Many senders at once: every delivery is sent exactly once.
func TestConcurrentSendersSendEachDeliveryOnce(t *testing.T) {
	f := setup(t)
	rx := newReceiver(t, nil)
	f.register(t, f.alice, rx.URL)
	f.register(t, f.bob, rx.URL)
	f.topUp(t, f.aliceAcct, 1_000_000)
	for range 20 {
		f.transfer(t, f.aliceAcct, f.bobAcct, f.alice, 100)
	}
	want := f.count(t, `SELECT count(*) FROM webhook_deliveries`)
	if want != 41 {
		t.Fatalf("deliveries = %d, want 41", want)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { f.sender.Run(ctx, 8, 10*time.Millisecond); close(done) }()
	deadline := time.Now().Add(10 * time.Second)
	for f.count(t, `SELECT count(*) FROM webhook_deliveries WHERE status = 'delivered'`) < want {
		if time.Now().After(deadline) {
			t.Fatal("not all delivered")
		}
		time.Sleep(20 * time.Millisecond)
	}
	cancel()
	<-done
	seen := map[string]int{}
	for _, r := range rx.requests() {
		seen[r.id]++
	}
	if len(seen) != want {
		t.Fatalf("%d distinct deliveries received, want %d", len(seen), want)
	}
	for id, n := range seen {
		if n != 1 {
			t.Errorf("delivery %s sent %d times", id, n)
		}
	}
}

// A removed endpoint gets nothing more, even for events queued before.
func TestRemovedEndpointGetsNothing(t *testing.T) {
	f := setup(t)
	rx := newReceiver(t, nil)
	ep := f.register(t, f.alice, rx.URL)
	f.topUp(t, f.aliceAcct, 100) // queued, not sent
	if err := db.WithTx(context.Background(), f.db.App, func(tx pgx.Tx) error {
		return webhooks.Delete(context.Background(), tx, f.alice, ep.ID)
	}); err != nil {
		t.Fatal(err)
	}
	f.topUp(t, f.aliceAcct, 100) // after removal: not queued
	f.sendAll(t)
	if n := len(rx.requests()); n != 0 {
		t.Fatalf("removed endpoint got %d requests", n)
	}
	if n := f.count(t, `SELECT count(*) FROM webhook_deliveries`); n != 1 {
		t.Fatalf("deliveries = %d, want 1 (from before removal)", n)
	}
	// Fan-out that read the endpoint just before it was removed queues a
	// delivery after removal; the sender drops it unsent.
	f.owner(t, `INSERT INTO webhook_deliveries (endpoint_id, event_id, direction, event_type, body)
		SELECT $1, id, 'debit', event_type, '{}' FROM outbox_events LIMIT 1`, ep.ID)
	f.sendAll(t)
	if n := len(rx.requests()); n != 0 {
		t.Fatalf("a delivery queued after removal was sent")
	}
	if n := f.count(t, `SELECT count(*) FROM webhook_deliveries WHERE status = 'pending'`); n != 0 {
		t.Fatalf("%d deliveries for a removed endpoint still pending", n)
	}
	// Bob cannot remove Alice's endpoint.
	ep2 := f.register(t, f.alice, rx.URL)
	err := db.WithTx(context.Background(), f.db.App, func(tx pgx.Tx) error {
		return webhooks.Delete(context.Background(), tx, f.bob, ep2.ID)
	})
	if err != webhooks.ErrNotOwner {
		t.Fatalf("bob deleting alice's endpoint: %v", err)
	}
}

// A malformed event fails in the outbox (and is retried there), queuing
// nothing; it does not take the notification down with a panic.
func TestMalformedEventQueuesNothing(t *testing.T) {
	f := setup(t)
	f.register(t, f.alice, newReceiver(t, nil).URL)
	f.owner(t, `INSERT INTO outbox_events (event_type, aggregate_id, payload) VALUES ('payment.succeeded', gen_random_uuid(), '{"type":"TRANSFER"}')`)
	if _, err := f.worker.Drain(context.Background()); err != nil {
		t.Fatal(err)
	}
	if n := f.count(t, `SELECT count(*) FROM webhook_deliveries`); n != 0 {
		t.Fatalf("%d deliveries from a malformed event", n)
	}
	if n := f.count(t, `SELECT count(*) FROM outbox_events WHERE last_error IS NOT NULL AND processed_at IS NULL`); n != 1 {
		t.Fatal("malformed event not recorded as failing")
	}
}
