package email_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"mime"
	"mime/quotedprintable"
	"net/mail"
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

const from = "receipts@fincore.test"

// transport records what a Sender sends; answer decides each attempt.
type transport struct {
	mu     sync.Mutex
	sent   []sentMail
	calls  atomic.Int32
	answer func(n int) error // n: 1-based attempt count
	block  chan struct{}     // if set, Send waits on it (or ctx)
}

type sentMail struct {
	to  string
	raw []byte
}

func (tr *transport) Send(ctx context.Context, to string, raw []byte) error {
	n := int(tr.calls.Add(1))
	if tr.block != nil {
		select {
		case <-tr.block:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	if tr.answer != nil {
		if err := tr.answer(n); err != nil {
			return err
		}
	}
	tr.mu.Lock()
	tr.sent = append(tr.sent, sentMail{to, raw})
	tr.mu.Unlock()
	return nil
}

func (tr *transport) mails() []sentMail {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	return append([]sentMail(nil), tr.sent...)
}

type fixture struct {
	db                 *testdb.DB
	admin, alice, bob  string
	aliceAcct, bobAcct string
	worker             *outbox.Worker
	sender             *email.Sender
	tr                 *transport
}

func setup(t *testing.T) *fixture {
	t.Helper()
	f := &fixture{db: testdb.New(t), tr: &transport{}}
	f.admin = f.user(t, "Admin", "admin@example.com", auth.RoleAdmin)
	f.alice = f.user(t, "Alice", "alice@example.com", auth.RoleUser)
	f.bob = f.user(t, "Bob", "bob@example.com", auth.RoleUser)
	f.aliceAcct, f.bobAcct = f.account(t, f.alice), f.account(t, f.bob)
	// As cmd/worker with email on.
	f.worker = &outbox.Worker{DB: f.db.App, Handlers: outbox.Combine(notifications.Handlers(), webhooks.Handlers(), email.Handlers(true))}
	f.sender = &email.Sender{DB: f.db.App, Transport: f.tr, From: from}
	return f
}

func (f *fixture) user(t *testing.T, name, address string, role auth.Role) string {
	t.Helper()
	var id auth.Identity
	if err := db.WithTx(context.Background(), f.db.Owner, func(tx pgx.Tx) error {
		var err error
		id, _, err = users.Create(context.Background(), tx, users.NewUser{Name: name, Email: address, Role: role})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return id.UserID
}

func (f *fixture) account(t *testing.T, owner string) string {
	t.Helper()
	var a accounts.Account
	if err := db.WithTx(context.Background(), f.db.App, func(tx pgx.Tx) error {
		var err error
		a, err = accounts.Create(context.Background(), tx, owner, "")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return a.ID
}

func (f *fixture) inTx(t *testing.T, fn func(tx pgx.Tx) error) {
	t.Helper()
	if err := db.WithTx(context.Background(), f.db.App, fn); err != nil {
		t.Fatal(err)
	}
}

func (f *fixture) drain(t *testing.T) {
	t.Helper()
	if _, err := f.worker.Drain(context.Background()); err != nil {
		t.Fatal(err)
	}
	if n := f.count(t, `SELECT count(*) FROM outbox_events WHERE processed_at IS NULL OR last_error IS NOT NULL`); n != 0 {
		var why string
		_ = f.db.Owner.QueryRow(context.Background(), `SELECT coalesce(last_error, '') FROM outbox_events WHERE last_error IS NOT NULL LIMIT 1`).Scan(&why)
		t.Fatalf("%d outbox events not handled: %s", n, why)
	}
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
	f.inTx(t, func(tx pgx.Tx) error {
		var err error
		p, err = fn(context.Background(), tx, r)
		return err
	})
	f.drain(t)
	return p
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

type queued struct {
	user, kind, to, subject, body, status string
	lastError                             *string
}

func (f *fixture) queued(t *testing.T) []queued {
	t.Helper()
	rows, err := f.db.Owner.Query(context.Background(), `
		SELECT user_id, kind, to_address, subject, body, status, last_error FROM email_messages ORDER BY created_at, kind`)
	if err != nil {
		t.Fatal(err)
	}
	out, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (queued, error) {
		var q queued
		err := r.Scan(&q.user, &q.kind, &q.to, &q.subject, &q.body, &q.status, &q.lastError)
		return q, err
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func (f *fixture) byKind(t *testing.T) map[string]queued {
	t.Helper()
	m := map[string]queued{}
	for _, q := range f.queued(t) {
		if _, dup := m[q.kind+"/"+q.user]; dup {
			t.Fatalf("two %s emails for %s", q.kind, q.user)
		}
		m[q.kind+"/"+q.user] = q
	}
	return m
}

// sendAll attempts every due message once.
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
	t.Fatal("messages are still due after 1000 attempts: retries are not backing off")
}

// parse reads a sent message: its headers, decoded subject and body.
func parse(t *testing.T, raw []byte) (*mail.Message, string, string) {
	t.Helper()
	m, err := mail.ReadMessage(bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("%v:\n%s", err, raw)
	}
	subject, err := new(mime.WordDecoder).DecodeHeader(m.Header.Get("Subject"))
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(quotedprintable.NewReader(m.Body))
	if err != nil {
		t.Fatal(err)
	}
	return m, subject, strings.ReplaceAll(string(body), "\r\n", "\n")
}

// A transfer emails a receipt to each side, with only what that side may
// know, and a top-up emails the receiver. The treasury has no owner and
// gets nothing.
func TestPaymentsQueueReceipts(t *testing.T) {
	f := setup(t)
	top := f.topUp(t, f.aliceAcct, 10_000)
	p := f.transfer(t, f.aliceAcct, f.bobAcct, f.alice, 2_500)

	got := f.byKind(t)
	if len(got) != 3 {
		t.Fatalf("%d emails, want 3: %+v", len(got), got)
	}
	tail := func(id string) string { return id[len(id)-4:] }
	for key, want := range map[string]struct {
		to, subject string
		lines       []string
	}{
		email.KindTopUpReceived + "/" + f.alice: {"alice@example.com", "Money added: ₹100.00",
			[]string{"Hi Alice,", "₹100.00 was added to your account ending " + tail(f.aliceAcct) + ".", "Payment ID: " + top.ID}},
		email.KindPaymentSent + "/" + f.alice: {"alice@example.com", "Payment sent: ₹25.00",
			[]string{"Hi Alice,", "You sent ₹25.00 to Bob.", "From your account ending " + tail(f.aliceAcct), "Payment ID: " + p.ID}},
		email.KindPaymentReceived + "/" + f.bob: {"bob@example.com", "Payment received: ₹25.00",
			[]string{"Hi Bob,", "You received ₹25.00 from Alice.", "To your account ending " + tail(f.bobAcct), "Payment ID: " + p.ID}},
	} {
		q, ok := got[key]
		if !ok {
			t.Fatalf("no %s", key)
		}
		if q.to != want.to || q.subject != want.subject || q.status != "pending" {
			t.Fatalf("%s: %+v", key, q)
		}
		for _, line := range append(want.lines, "Time: ", " IST", "turn off \"Email receipts\"") {
			if !strings.Contains(q.body, line) {
				t.Fatalf("%s body lacks %q:\n%s", key, line, q.body)
			}
		}
		// No balances: Alice has ₹75.00 left and Bob ₹25.00, which only
		// the amount happens to equal for Bob.
		if strings.Contains(q.body, "75.00") || strings.Contains(strings.ToLower(q.body), "balance") {
			t.Fatalf("%s shows a balance:\n%s", key, q.body)
		}
		if strings.Contains(q.body, f.aliceAcct) || strings.Contains(q.body, f.bobAcct) {
			t.Fatalf("%s shows a full account ID", key)
		}
	}

	f.sendAll(t)
	mails := f.tr.mails()
	if len(mails) != 3 {
		t.Fatalf("%d sent", len(mails))
	}
	ids := map[string]bool{}
	for _, s := range mails {
		m, subject, body := parse(t, s.raw)
		if m.Header.Get("To") != s.to || !strings.HasPrefix(subject, "Mon") && !strings.HasPrefix(subject, "Pay") || !strings.HasPrefix(body, "Hi ") {
			t.Fatalf("sent %s: To %q, subject %q", s.to, m.Header.Get("To"), subject)
		}
		ids[m.Header.Get("Message-Id")] = true
	}
	if len(ids) != 3 {
		t.Fatal("Message-IDs are not unique")
	}
	if n := f.count(t, `SELECT count(*) FROM email_messages WHERE status = 'sent' AND sent_at IS NOT NULL AND attempts = 1 AND last_error IS NULL`); n != 3 {
		t.Fatalf("%d recorded as sent", n)
	}
}

// Moving money between one's own accounts sends both receipts to one user.
func TestOwnTransferSendsBothReceipts(t *testing.T) {
	f := setup(t)
	second := f.account(t, f.alice)
	f.topUp(t, f.aliceAcct, 1_000)
	f.transfer(t, f.aliceAcct, second, f.alice, 100)
	got := f.byKind(t)
	if _, ok := got[email.KindPaymentSent+"/"+f.alice]; !ok {
		t.Fatal("no sent receipt")
	}
	if q, ok := got[email.KindPaymentReceived+"/"+f.alice]; !ok || !strings.Contains(q.body, "from Alice") {
		t.Fatalf("received receipt %+v", q)
	}
}

// Receipts can be turned off; security emails cannot.
func TestReceiptsOffStillSendsSecurityEmails(t *testing.T) {
	f := setup(t)
	f.owner(t, `UPDATE users SET email_receipts = false WHERE id = $1`, f.bob)
	f.topUp(t, f.aliceAcct, 1_000)
	f.topUp(t, f.bobAcct, 1_000)
	f.transfer(t, f.aliceAcct, f.bobAcct, f.alice, 100)
	f.transfer(t, f.bobAcct, f.aliceAcct, f.bob, 100)
	for _, q := range f.queued(t) {
		if q.user == f.bob {
			t.Fatalf("bob turned receipts off but got %s", q.kind)
		}
	}
	if n := len(f.queued(t)); n != 3 { // alice: top-up, sent, received
		t.Fatalf("%d emails for alice, want 3", n)
	}
	var hook webhooks.Endpoint
	f.inTx(t, func(tx pgx.Tx) error {
		var err error
		hook, err = webhooks.Create(context.Background(), tx, f.bob, "https://shop.example.com/hooks")
		return err
	})
	f.drain(t)
	q, ok := f.byKind(t)[email.KindWebhookCreated+"/"+f.bob]
	if !ok || q.subject != "Security alert: a webhook was added" || !strings.Contains(q.body, "https://shop.example.com/hooks") ||
		!strings.Contains(q.body, "always sent") {
		t.Fatalf("security email %+v", q)
	}
	_ = hook
}

// Every security event emails its user, with what happened and when.
func TestSecurityEmails(t *testing.T) {
	f := setup(t)
	var hook webhooks.Endpoint
	f.inTx(t, func(tx pgx.Tx) error {
		var err error
		hook, err = webhooks.Create(context.Background(), tx, f.alice, "https://shop.example.com/fincore")
		return err
	})
	f.inTx(t, func(tx pgx.Tx) error {
		_, err := webhooks.RotateSecret(context.Background(), tx, f.alice, hook.ID)
		return err
	})
	at := time.Date(2026, 12, 4, 6, 0, 0, 0, time.UTC)
	f.inTx(t, func(tx pgx.Tx) error {
		if err := outbox.Write(context.Background(), tx, outbox.SessionsEnded, f.bob, outbox.SecurityEvent{UserID: f.bob, At: at}); err != nil {
			return err
		}
		return outbox.Write(context.Background(), tx, outbox.PasswordChanged, f.bob, outbox.SecurityEvent{UserID: f.bob, At: at})
	})
	f.drain(t)
	got := f.byKind(t)
	for key, want := range map[string]struct{ subject, text string }{
		email.KindWebhookCreated + "/" + f.alice:       {"Security alert: a webhook was added", "https://shop.example.com/fincore"},
		email.KindWebhookSecretRotated + "/" + f.alice: {"Security alert: a webhook secret was changed", "The old secret keeps working for 24 hours"},
		email.KindSessionsEnded + "/" + f.bob:          {"Security alert: you were signed out everywhere", "At 4 Dec 2026, 11:30 IST a sign-in token"},
		email.KindPasswordChanged + "/" + f.bob:        {"Security alert: your password was changed", "At 4 Dec 2026, 11:30 IST the password"},
	} {
		q, ok := got[key]
		if !ok || q.subject != want.subject || !strings.Contains(q.body, want.text) || !strings.Contains(q.body, "always sent") {
			t.Fatalf("%s: %+v", key, q)
		}
	}
	if len(got) != 4 {
		t.Fatalf("%d emails", len(got))
	}
}

// The outbox is at-least-once: an event handled again queues nothing new.
func TestRedeliveredEventsQueueNoMoreEmails(t *testing.T) {
	f := setup(t)
	f.topUp(t, f.aliceAcct, 1_000)
	f.transfer(t, f.aliceAcct, f.bobAcct, f.alice, 100)
	f.inTx(t, func(tx pgx.Tx) error {
		_, err := webhooks.Create(context.Background(), tx, f.alice, "https://shop.example.com/x")
		return err
	})
	f.drain(t)
	before := f.count(t, `SELECT count(*) FROM email_messages`)
	if before != 4 {
		t.Fatalf("emails = %d, want 4", before)
	}
	f.owner(t, `UPDATE outbox_events SET processed_at = NULL`)
	f.drain(t)
	if after := f.count(t, `SELECT count(*) FROM email_messages`); after != before {
		t.Fatalf("emails %d -> %d after redelivery", before, after)
	}
}

// Names and addresses are user data. A name cannot add a header or fake
// lines in the body, and an address that is not plain is never sent to.
func TestHostileNamesAndAddresses(t *testing.T) {
	f := setup(t)
	mallory := f.user(t, "Mallory\r\nBcc: victim@example.com\r\n\r\nYour account is locked.\u202E", "mallory@example.com", auth.RoleUser)
	eve := f.user(t, "Eve", "eve@example.com\r\nBcc: victim@example.com", auth.RoleUser)
	trudy := f.user(t, "Trudy", "trudy\u2028@example.com", auth.RoleUser) // net/mail would accept it
	malloryAcct, eveAcct, trudyAcct := f.account(t, mallory), f.account(t, eve), f.account(t, trudy)
	f.topUp(t, malloryAcct, 1_000)
	f.topUp(t, eveAcct, 1_000)
	f.topUp(t, trudyAcct, 1_000)
	f.transfer(t, malloryAcct, f.aliceAcct, mallory, 100)

	got := f.byKind(t)
	q := got[email.KindPaymentReceived+"/"+f.alice]
	if !strings.Contains(q.body, "You received ₹1.00 from Mallory Bcc: victim@example.com Your account is locked..\n") {
		t.Fatalf("name not cleaned:\n%s", q.body)
	}
	bad := got[email.KindTopUpReceived+"/"+eve]
	if bad.status != "failed" || bad.lastError == nil || *bad.lastError != "invalid recipient address" ||
		strings.ContainsAny(bad.to, "\r\n") {
		t.Fatalf("eve's message %+v", bad)
	}
	// Refused, and stored without the line separator.
	if q := got[email.KindTopUpReceived+"/"+trudy]; q.status != "failed" || q.to != "trudy @example.com" {
		t.Fatalf("trudy's message %+v", q)
	}
	if strings.Contains(got[email.KindTopUpReceived+"/"+mallory].body, "\u202E") {
		t.Fatal("a direction override survived")
	}

	f.sendAll(t)
	for _, s := range f.tr.mails() {
		if strings.Contains(s.to, "victim") || strings.Contains(s.to, "eve") || strings.Contains(s.to, "trudy") {
			t.Fatalf("sent to %q", s.to)
		}
		m, _, _ := parse(t, s.raw)
		if len(m.Header["To"]) != 1 || m.Header.Get("Bcc") != "" || m.Header.Get("Cc") != "" {
			t.Fatalf("headers %v", m.Header)
		}
		if bytes.Contains(s.raw, []byte("\r\nBcc:")) {
			t.Fatalf("a Bcc line in the message:\n%s", s.raw)
		}
	}
	if len(f.tr.mails()) != 3 { // mallory: top-up, sent; alice: received
		t.Fatalf("%d sent", len(f.tr.mails()))
	}
}

// With email off, security events are acknowledged and nothing is queued;
// without that they would fail and be retried forever.
func TestEmailOffQueuesNothing(t *testing.T) {
	f := setup(t)
	f.worker.Handlers = outbox.Combine(notifications.Handlers(), webhooks.Handlers(), email.Handlers(false))
	f.topUp(t, f.aliceAcct, 1_000)
	f.inTx(t, func(tx pgx.Tx) error {
		if err := outbox.Write(context.Background(), tx, outbox.SessionsEnded, f.alice, outbox.SecurityEvent{UserID: f.alice, At: time.Now()}); err != nil {
			return err
		}
		if err := outbox.Write(context.Background(), tx, outbox.PasswordChanged, f.alice, outbox.SecurityEvent{UserID: f.alice, At: time.Now()}); err != nil {
			return err
		}
		_, err := webhooks.Create(context.Background(), tx, f.alice, "https://shop.example.com/x")
		return err
	})
	f.drain(t) // fails if any event is left unhandled
	if n := f.count(t, `SELECT count(*) FROM email_messages`); n != 0 {
		t.Fatalf("%d emails queued with email off", n)
	}
	if n := f.count(t, `SELECT count(*) FROM notifications`); n != 1 {
		t.Fatalf("the top-up's notification is missing: %d", n)
	}
}

// A malformed security event is not silently dropped.
func TestMalformedSecurityEventFails(t *testing.T) {
	f := setup(t)
	for _, payload := range []any{
		outbox.SecurityEvent{UserID: "not-a-uuid", At: time.Now()},
		outbox.SecurityEvent{UserID: f.alice},                                                // no time
		outbox.SecurityEvent{UserID: "00000000-0000-4000-8000-000000000000", At: time.Now()}, // no such user
	} {
		f.inTx(t, func(tx pgx.Tx) error {
			return outbox.Write(context.Background(), tx, outbox.PasswordChanged, f.alice, payload)
		})
	}
	if _, err := f.worker.Drain(context.Background()); err != nil {
		t.Fatal(err)
	}
	if n := f.count(t, `SELECT count(*) FROM outbox_events WHERE last_error IS NOT NULL`); n != 3 {
		t.Fatalf("%d of 3 malformed events recorded as failing", n)
	}
	if n := f.count(t, `SELECT count(*) FROM email_messages`); n != 0 {
		t.Fatalf("%d emails", n)
	}
}

func (f *fixture) oneQueued(t *testing.T) {
	t.Helper()
	f.topUp(t, f.aliceAcct, 1_000)
	if n := f.count(t, `SELECT count(*) FROM email_messages`); n != 1 {
		t.Fatalf("%d queued", n)
	}
}

// A temporary failure is retried, with backoff, until it is sent.
func TestTemporaryFailuresAreRetried(t *testing.T) {
	f := setup(t)
	f.oneQueued(t)
	f.tr.answer = func(n int) error {
		if n < 3 {
			return errors.New("451 4.3.0 try again later")
		}
		return nil
	}
	f.sendAll(t) // the first attempt fails and backs off 30 s
	var attempts int
	var lastErr string
	var wait time.Duration
	if err := f.db.Owner.QueryRow(context.Background(), `
		SELECT attempts, last_error, extract(epoch FROM next_attempt_at - now())::int * interval '1 second'
		FROM email_messages`).Scan(&attempts, &lastErr, &wait); err != nil {
		t.Fatal(err)
	}
	if attempts != 1 || !strings.Contains(lastErr, "try again later") || wait < 25*time.Second || wait > 31*time.Second {
		t.Fatalf("after one failure: attempts %d, error %q, next in %v", attempts, lastErr, wait)
	}
	f.sender.Backoff = func(int) time.Duration { return 0 }
	f.owner(t, `UPDATE email_messages SET next_attempt_at = now()`)
	f.sendAll(t)
	if n := f.count(t, `SELECT count(*) FROM email_messages WHERE status = 'sent' AND attempts = 3 AND last_error IS NULL`); n != 1 {
		t.Fatal("not sent on the third attempt")
	}
	if len(f.tr.mails()) != 1 {
		t.Fatalf("%d sent", len(f.tr.mails()))
	}
}

// A permanent refusal fails at once: retrying for a day would not help.
func TestPermanentRefusalFailsAtOnce(t *testing.T) {
	f := setup(t)
	f.oneQueued(t)
	f.tr.answer = func(int) error {
		return email.PermanentError{Err: errors.New("550 5.1.1 no such mailbox")}
	}
	f.sender.Backoff = func(int) time.Duration { return 0 }
	f.sendAll(t)
	if got := f.tr.calls.Load(); got != 1 {
		t.Fatalf("%d attempts", got)
	}
	if n := f.count(t, `SELECT count(*) FROM email_messages WHERE status = 'failed' AND last_error LIKE '550%'`); n != 1 {
		t.Fatal("not failed with the server's reply")
	}
}

// A message still failing 24 hours after it was queued is given up: when
// the next attempt (30 s away) would fall after the window, not before.
func TestGivesUpAfterADay(t *testing.T) {
	f := setup(t)
	f.tr.answer = func(int) error { return errors.New("connection refused") }
	f.topUp(t, f.aliceAcct, 1_000)
	f.topUp(t, f.bobAcct, 1_000)
	// Alice's window ends in 15 s, Bob's in 60 s.
	f.owner(t, `UPDATE email_messages SET created_at = now() - interval '23 hours 59 minutes 45 seconds' WHERE user_id = $1`, f.alice)
	f.owner(t, `UPDATE email_messages SET created_at = now() - interval '23 hours 59 minutes' WHERE user_id = $1`, f.bob)
	f.sendAll(t)
	if n := f.count(t, `SELECT count(*) FROM email_messages WHERE status = 'failed' AND attempts = 1 AND user_id = $1`, f.alice); n != 1 {
		t.Fatal("not given up when the next attempt would fall after 24 hours")
	}
	if n := f.count(t, `SELECT count(*) FROM email_messages WHERE status = 'pending' AND user_id = $1`, f.bob); n != 1 {
		t.Fatal("given up while the next attempt still falls within 24 hours")
	}
}

// A stored address that is not plain (inserted by anything but the queue
// handler) is never handed to SMTP.
func TestStoredBadAddressIsNeverSent(t *testing.T) {
	f := setup(t)
	f.oneQueued(t)
	f.owner(t, `UPDATE email_messages SET to_address = 'alice@example.com (x), victim@example.com'`)
	f.sendAll(t)
	if f.tr.calls.Load() != 0 {
		t.Fatal("sent")
	}
	if n := f.count(t, `SELECT count(*) FROM email_messages WHERE status = 'failed' AND last_error = 'invalid recipient address'`); n != 1 {
		t.Fatal("not failed")
	}
}

// Several senders at once send each message exactly once.
func TestConcurrentSendersSendEachOnce(t *testing.T) {
	f := setup(t)
	f.topUp(t, f.aliceAcct, 100_000)
	for range 15 {
		f.transfer(t, f.aliceAcct, f.bobAcct, f.alice, 100)
	}
	want := f.count(t, `SELECT count(*) FROM email_messages`) // 1 + 2*15
	f.tr.answer = func(int) error { time.Sleep(2 * time.Millisecond); return nil }
	var wg sync.WaitGroup
	for range 6 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			s := &email.Sender{DB: f.db.App, Transport: f.tr, From: from}
			for {
				found, err := s.ProcessOne(context.Background())
				if err != nil {
					t.Error(err)
					return
				}
				if !found {
					return
				}
			}
		}()
	}
	wg.Wait()
	seen := map[string]int{}
	for _, s := range f.tr.mails() {
		m, _, _ := parse(t, s.raw)
		seen[m.Header.Get("Message-Id")]++
	}
	if len(seen) != want || int(f.tr.calls.Load()) != want {
		t.Fatalf("%d distinct of %d sent in %d calls", len(seen), want, f.tr.calls.Load())
	}
	for id, n := range seen {
		if n != 1 {
			t.Fatalf("%s sent %d times", id, n)
		}
	}
}

// While one sender is sending a message, the lease hides it from others.
func TestClaimedMessageIsHiddenWhileSent(t *testing.T) {
	f := setup(t)
	f.oneQueued(t)
	f.tr.block = make(chan struct{})
	done := make(chan error, 1)
	go func() {
		_, err := f.sender.ProcessOne(context.Background())
		done <- err
	}()
	for f.tr.calls.Load() == 0 {
		time.Sleep(time.Millisecond)
	}
	other := &email.Sender{DB: f.db.App, Transport: &transport{}, From: from}
	if found, err := other.ProcessOne(context.Background()); err != nil || found {
		t.Fatalf("a second sender claimed it: %v, %v", found, err)
	}
	close(f.tr.block)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if n := f.count(t, `SELECT count(*) FROM email_messages WHERE status = 'sent' AND attempts = 1`); n != 1 {
		t.Fatal("not sent once")
	}
}

// Shutting down mid-send leaves the message to be retried after the lease,
// without recording a failure that was ours.
func TestShutdownMidSendLeavesItPending(t *testing.T) {
	f := setup(t)
	f.oneQueued(t)
	f.tr.block = make(chan struct{})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = f.sender.ProcessOne(ctx)
	}()
	for f.tr.calls.Load() == 0 {
		time.Sleep(time.Millisecond)
	}
	cancel()
	<-done
	if n := f.count(t, `SELECT count(*) FROM email_messages WHERE status = 'pending' AND attempts = 1 AND last_error IS NULL AND next_attempt_at > now() + interval '50 seconds'`); n != 1 {
		t.Fatal("not left pending under its lease")
	}
}

func TestRunSendsUntilStopped(t *testing.T) {
	f := setup(t)
	f.oneQueued(t)
	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() {
		f.sender.Run(ctx, 2, 10*time.Millisecond)
		close(stopped)
	}()
	deadline := time.Now().Add(5 * time.Second)
	for len(f.tr.mails()) == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	f.topUp(t, f.bobAcct, 1_000) // queued while running
	for len(f.tr.mails()) < 2 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	select {
	case <-stopped:
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not stop")
	}
	if n := len(f.tr.mails()); n != 2 {
		t.Fatalf("%d sent", n)
	}
}
