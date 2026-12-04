package stream_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/nandini7486/fincore/backend/internal/accounts"
	"github.com/nandini7486/fincore/backend/internal/auth"
	"github.com/nandini7486/fincore/backend/internal/email"
	"github.com/nandini7486/fincore/backend/internal/notifications"
	"github.com/nandini7486/fincore/backend/internal/outbox"
	"github.com/nandini7486/fincore/backend/internal/payments"
	"github.com/nandini7486/fincore/backend/internal/platform/db"
	"github.com/nandini7486/fincore/backend/internal/stream"
	"github.com/nandini7486/fincore/backend/internal/testutil/testdb"
	"github.com/nandini7486/fincore/backend/internal/users"
	"github.com/nandini7486/fincore/backend/internal/webhooks"
)

// --- NATS -------------------------------------------------------------

// natsServer starts an in-process NATS server with JetStream. port 0 picks
// a free one.
func natsServer(t *testing.T, port int) *server.Server {
	t.Helper()
	if port == 0 {
		port = -1
	}
	s, err := server.NewServer(&server.Options{Host: "127.0.0.1", Port: port, JetStream: true,
		StoreDir: t.TempDir(), NoLog: true, NoSigs: true})
	if err != nil {
		t.Fatal(err)
	}
	go s.Start()
	if !s.ReadyForConnections(10 * time.Second) {
		t.Fatal("NATS did not start")
	}
	t.Cleanup(s.Shutdown)
	return s
}

func freePort(t *testing.T) int {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port
}

func connect(t *testing.T, url string) *stream.JetStream {
	t.Helper()
	bus, err := stream.Connect(url, "", "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(bus.Close)
	return bus
}

// stored returns every message in the stream, in order.
func stored(t *testing.T, url string) []*jetstream.RawStreamMsg {
	t.Helper()
	nc, err := nats.Connect(url)
	if err != nil {
		t.Fatal(err)
	}
	defer nc.Close()
	js, _ := jetstream.New(nc)
	ctx := context.Background()
	st, err := js.Stream(ctx, stream.StreamName)
	if err != nil {
		t.Fatal(err)
	}
	info, err := st.Info(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var out []*jetstream.RawStreamMsg
	for seq := info.State.FirstSeq; seq <= info.State.LastSeq && info.State.Msgs > 0; seq++ {
		m, err := st.GetMsg(ctx, seq)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, m)
	}
	return out
}

// bus wraps a Bus: it counts calls and can fail or block them.
type bus struct {
	inner stream.Bus
	calls atomic.Int32
	fail  func(n int) error
	block chan struct{}
}

func (b *bus) Publish(ctx context.Context, subject string, data []byte, id string) error {
	n := int(b.calls.Add(1))
	if b.block != nil {
		select {
		case <-b.block:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	if b.fail != nil {
		if err := b.fail(n); err != nil {
			return err
		}
	}
	if b.inner == nil {
		return nil
	}
	return b.inner.Publish(ctx, subject, data, id)
}

// --- database ---------------------------------------------------------

type fixture struct {
	db                 *testdb.DB
	admin, alice, bob  string
	aliceAcct, bobAcct string
	worker             *outbox.Worker
}

func setup(t *testing.T) *fixture {
	t.Helper()
	f := &fixture{db: testdb.New(t)}
	f.admin = f.user(t, "Admin", "admin@example.com", auth.RoleAdmin)
	f.alice = f.user(t, "Alice", "alice@example.com", auth.RoleUser)
	f.bob = f.user(t, "Bob", "bob@example.com", auth.RoleUser)
	f.aliceAcct, f.bobAcct = f.account(t, f.alice), f.account(t, f.bob)
	// As cmd/worker with NATS on (and email off).
	f.worker = &outbox.Worker{DB: f.db.App, Handlers: outbox.Combine(
		notifications.Handlers(), webhooks.Handlers(), email.Handlers(false), stream.Handlers(true))}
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
	f.inTx(t, func(tx pgx.Tx) error {
		var err error
		a, err = accounts.Create(context.Background(), tx, owner, "")
		return err
	})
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

func (f *fixture) topUp(t *testing.T, acct string, minor int64) payments.Payment {
	return f.pay(t, payments.CreateTopUp, payments.Request{ReceiverID: acct, Amount: minor, Currency: "INR", InitiatedBy: f.admin})
}

func (f *fixture) transfer(t *testing.T, from, to, by string, minor int64) payments.Payment {
	return f.pay(t, payments.CreateTransfer, payments.Request{SenderID: from, ReceiverID: to, Amount: minor, Currency: "INR", InitiatedBy: by})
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

func (f *fixture) publisher(b stream.Bus) *stream.Publisher {
	return &stream.Publisher{DB: f.db.App, Bus: b}
}

// publishAll publishes every due message.
func (f *fixture) publishAll(t *testing.T, p *stream.Publisher) {
	t.Helper()
	for {
		found, err := p.ProcessOne(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if !found {
			return
		}
	}
}

// --- tests ------------------------------------------------------------

func TestPaymentsArePublished(t *testing.T) {
	f := setup(t)
	ns := natsServer(t, 0)
	top := f.topUp(t, f.aliceAcct, 10_000)
	tr := f.transfer(t, f.aliceAcct, f.bobAcct, f.alice, 2_500)
	// A failed transfer writes no event, so it is not published.
	f.inTx(t, func(tx pgx.Tx) error {
		_, err := payments.CreateTransfer(context.Background(), tx, payments.Request{SenderID: f.bobAcct,
			ReceiverID: f.aliceAcct, Amount: 1_000_000, Currency: "INR", InitiatedBy: f.bob})
		return err
	})
	f.drain(t)
	if n := f.count(t, `SELECT count(*) FROM stream_messages WHERE status = 'pending'`); n != 2 {
		t.Fatalf("queued %d, want 2", n)
	}
	var var1 obs
	p := f.publisher(connect(t, ns.ClientURL()))
	p.Observe = var1.observe
	f.publishAll(t, p)
	if n := f.count(t, `SELECT count(*) FROM stream_messages WHERE status = 'published' AND published_at IS NOT NULL AND attempts = 1 AND last_error IS NULL`); n != 2 {
		t.Fatalf("published %d, want 2", n)
	}
	if got := var1.get(); got["published"] != 2 || len(got) != 1 {
		t.Fatalf("observed %v", got)
	}

	msgs := stored(t, ns.ClientURL())
	if len(msgs) != 2 {
		t.Fatalf("stream holds %d messages, want 2", len(msgs))
	}
	want := map[string]payments.Payment{"fincore.events.topup.succeeded": top, "fincore.events.payment.succeeded": tr}
	for _, m := range msgs {
		p, ok := want[m.Subject]
		if !ok {
			t.Fatalf("unexpected subject %s", m.Subject)
		}
		var env stream.Envelope
		dec := json.NewDecoder(strings.NewReader(string(m.Data)))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&env); err != nil {
			t.Fatalf("%s: %v in %s", m.Subject, err, m.Data)
		}
		var eventID string
		if err := f.db.Owner.QueryRow(context.Background(),
			`SELECT id FROM outbox_events WHERE aggregate_id = $1`, p.ID).Scan(&eventID); err != nil {
			t.Fatal(err)
		}
		if env.Schema != 1 || env.ID != eventID || m.Header.Get("Nats-Msg-Id") != eventID ||
			env.Data.PaymentID != p.ID || env.Data.AmountMinor != p.Amount || env.Data.Currency != "INR" ||
			env.Data.ReceiverAccountID != p.ReceiverID || env.OccurredAt.IsZero() || env.OccurredAt.Location() != time.UTC {
			t.Fatalf("%s: envelope %+v, msg id %q, payment %+v", m.Subject, env, m.Header.Get("Nats-Msg-Id"), p)
		}
		// Payment facts only: no names, addresses or balances.
		for _, leak := range []string{"Alice", "Bob", "@example.com", "balance"} {
			if strings.Contains(string(m.Data), leak) {
				t.Fatalf("%s carries %q: %s", m.Subject, leak, m.Data)
			}
		}
		delete(want, m.Subject)
	}
	// The stream is created as configured.
	nc, _ := nats.Connect(ns.ClientURL())
	defer nc.Close()
	js, _ := jetstream.New(nc)
	st, err := js.Stream(context.Background(), stream.StreamName)
	if err != nil {
		t.Fatal(err)
	}
	cfg := st.CachedInfo().Config
	if cfg.Duplicates != 10*time.Minute || cfg.MaxAge != 7*24*time.Hour || cfg.Storage != jetstream.FileStorage ||
		cfg.MaxBytes != 256<<20 || len(cfg.Subjects) != 1 || cfg.Subjects[0] != "fincore.events.>" {
		t.Fatalf("stream config %+v", cfg)
	}
}

type obs struct {
	mu sync.Mutex
	n  map[string]int
}

func (o *obs) observe(result string, _ time.Duration) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.n == nil {
		o.n = map[string]int{}
	}
	o.n[result]++
}

func (o *obs) get() map[string]int {
	o.mu.Lock()
	defer o.mu.Unlock()
	out := map[string]int{}
	for k, v := range o.n {
		out[k] = v
	}
	return out
}

func TestRedeliveryIsQueuedAndStoredOnce(t *testing.T) {
	f := setup(t)
	ns := natsServer(t, 0)
	f.topUp(t, f.aliceAcct, 1_000)
	f.transfer(t, f.aliceAcct, f.bobAcct, f.alice, 100)
	// The outbox delivers every event again: nothing more is queued.
	f.owner(t, `UPDATE outbox_events SET processed_at = NULL`)
	f.drain(t)
	if n := f.count(t, `SELECT count(*) FROM stream_messages`); n != 2 {
		t.Fatalf("queued %d after redelivery, want 2", n)
	}
	p := f.publisher(connect(t, ns.ClientURL()))
	f.publishAll(t, p)
	// A publisher died after NATS stored the messages but before it
	// recorded that: both are sent again. The duplicate window drops them.
	f.owner(t, `UPDATE stream_messages SET status = 'pending', published_at = NULL, next_attempt_at = now()`)
	f.publishAll(t, p)
	if n := f.count(t, `SELECT count(*) FROM stream_messages WHERE status = 'published' AND attempts = 2`); n != 2 {
		t.Fatalf("republished %d, want 2", n)
	}
	if got := len(stored(t, ns.ClientURL())); got != 2 {
		t.Fatalf("stream holds %d messages after a resend, want 2", got)
	}
}

func TestStreamOffQueuesNothing(t *testing.T) {
	f := setup(t)
	f.worker.Handlers = outbox.Combine(notifications.Handlers(), webhooks.Handlers(), email.Handlers(false), stream.Handlers(false))
	f.topUp(t, f.aliceAcct, 1_000)
	f.transfer(t, f.aliceAcct, f.bobAcct, f.alice, 100)
	if n := f.count(t, `SELECT count(*) FROM stream_messages`); n != 0 {
		t.Fatalf("queued %d with NATS off", n)
	}
	if n := f.count(t, `SELECT count(*) FROM notifications`); n != 2 {
		t.Fatalf("notifications = %d: other handlers must still run", n)
	}
}

// A payment event the outbox handler cannot vouch for is never published:
// it fails (and is retried, visibly) instead.
func TestMalformedPaymentEventsAreNotPublished(t *testing.T) {
	f := setup(t)
	f.worker.Handlers = stream.Handlers(true) // only this handler: other handlers would also refuse
	good := outbox.SucceededEvent{PaymentID: "11111111-1111-4111-8111-111111111111", Type: "TRANSFER",
		SenderAccountID: f.aliceAcct, ReceiverAccountID: f.bobAcct, AmountMinor: 100, Currency: "INR", InitiatedBy: f.alice}
	cases := map[string]struct {
		typ     string
		payload any
	}{
		"unknown field":     {outbox.PaymentSucceeded, map[string]any{"payment_id": good.PaymentID, "type": "TRANSFER", "sender_account_id": f.aliceAcct, "receiver_account_id": f.bobAcct, "amount_minor": 100, "currency": "INR", "initiated_by_user_id": f.alice, "email": "alice@example.com"}},
		"top-up as payment": {outbox.PaymentSucceeded, func() any { e := good; e.Type = "TOPUP"; return e }()},
		"payment as top-up": {outbox.TopUpSucceeded, good},
		"bad payment id":    {outbox.PaymentSucceeded, func() any { e := good; e.PaymentID = "x"; return e }()},
		"bad account id":    {outbox.PaymentSucceeded, func() any { e := good; e.ReceiverAccountID = "x"; return e }()},
		"zero amount":       {outbox.PaymentSucceeded, func() any { e := good; e.AmountMinor = 0; return e }()},
		"negative amount":   {outbox.PaymentSucceeded, func() any { e := good; e.AmountMinor = -5; return e }()},
		"other currency":    {outbox.PaymentSucceeded, func() any { e := good; e.Currency = "USD"; return e }()},
		"not an object":     {outbox.PaymentSucceeded, []int{1, 2}},
	}
	for _, c := range cases {
		f.inTx(t, func(tx pgx.Tx) error {
			return outbox.Write(context.Background(), tx, c.typ, f.alice, c.payload)
		})
	}
	f.inTx(t, func(tx pgx.Tx) error { // and one good event, which goes through
		return outbox.Write(context.Background(), tx, outbox.PaymentSucceeded, f.alice, good)
	})
	if _, err := f.worker.Drain(context.Background()); err != nil {
		t.Fatal(err)
	}
	if n := f.count(t, `SELECT count(*) FROM outbox_events WHERE last_error IS NOT NULL AND processed_at IS NULL`); n != len(cases) {
		t.Fatalf("%d of %d malformed events failed", n, len(cases))
	}
	if n := f.count(t, `SELECT count(*) FROM stream_messages`); n != 1 {
		t.Fatalf("queued %d, want only the good one", n)
	}
}

// NATS down: messages wait, with the error recorded and a backoff, and go
// out once it is back. The worker starts without NATS.
func TestNATSDownThenBack(t *testing.T) {
	f := setup(t)
	port := freePort(t)
	b := connect(t, fmt.Sprintf("nats://127.0.0.1:%d", port)) // nothing listening yet
	if b.Connected() {
		t.Fatal("connected to nothing")
	}
	f.topUp(t, f.aliceAcct, 1_000)
	var o obs
	p := f.publisher(b)
	p.Observe = o.observe
	start := time.Now()
	if found, err := p.ProcessOne(context.Background()); !found || err != nil {
		t.Fatalf("ProcessOne = %v, %v", found, err)
	}
	if time.Since(start) > time.Second {
		t.Fatalf("a publish to a missing server took %v", time.Since(start))
	}
	var attempts int
	var lastErr string
	var wait float64
	if err := f.db.Owner.QueryRow(context.Background(), `SELECT attempts, last_error, EXTRACT(EPOCH FROM next_attempt_at - now())
		FROM stream_messages WHERE status = 'pending'`).Scan(&attempts, &lastErr, &wait); err != nil {
		t.Fatal(err)
	}
	if attempts != 1 || lastErr == "" || wait <= 0 || wait > 1.5 {
		t.Fatalf("after a failure: attempts %d, error %q, next in %.2fs (want about 1s)", attempts, lastErr, wait)
	}
	if found, _ := p.ProcessOne(context.Background()); found {
		t.Fatal("retried before its backoff")
	}
	if o.get()["retry"] != 1 {
		t.Fatalf("observed %v", o.get())
	}

	ns := natsServer(t, port)
	deadline := time.Now().Add(10 * time.Second)
	for !b.Connected() && time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
	}
	if !b.Connected() {
		t.Fatal("did not reconnect")
	}
	f.owner(t, `UPDATE stream_messages SET next_attempt_at = now()`)
	f.publishAll(t, p)
	if n := f.count(t, `SELECT count(*) FROM stream_messages WHERE status = 'published' AND attempts = 2 AND last_error IS NULL`); n != 1 {
		t.Fatal("not published once NATS was back")
	}
	if len(stored(t, ns.ClientURL())) != 1 {
		t.Fatal("stream does not hold it")
	}
}

// Someone deletes the stream: the next publish fails, and the one after
// that creates it again.
func TestDeletedStreamIsCreatedAgain(t *testing.T) {
	f := setup(t)
	ns := natsServer(t, 0)
	p := f.publisher(connect(t, ns.ClientURL()))
	f.topUp(t, f.aliceAcct, 1_000)
	f.publishAll(t, p)

	nc, _ := nats.Connect(ns.ClientURL())
	defer nc.Close()
	js, _ := jetstream.New(nc)
	if err := js.DeleteStream(context.Background(), stream.StreamName); err != nil {
		t.Fatal(err)
	}
	f.topUp(t, f.aliceAcct, 2_000)
	f.publishAll(t, p) // fails: the stream is gone
	if n := f.count(t, `SELECT count(*) FROM stream_messages WHERE status = 'pending' AND last_error IS NOT NULL`); n != 1 {
		t.Fatalf("%d failed publishes recorded, want 1", n)
	}
	f.owner(t, `UPDATE stream_messages SET next_attempt_at = now() WHERE status = 'pending'`)
	f.publishAll(t, p)
	if n := f.count(t, `SELECT count(*) FROM stream_messages WHERE status = 'pending'`); n != 0 {
		t.Fatal("still pending after the stream was recreated")
	}
	if got := len(stored(t, ns.ClientURL())); got != 1 {
		t.Fatalf("new stream holds %d, want the one message published after deletion", got)
	}
}

// A subject outside the stream is refused, not silently dropped by core
// NATS: the stream must acknowledge every publish.
func TestPublishOutsideTheStreamFails(t *testing.T) {
	ns := natsServer(t, 0)
	b := connect(t, ns.ClientURL())
	if err := b.Publish(context.Background(), "fincore.events.x", []byte(`{}`), "a"); err != nil {
		t.Fatal(err)
	}
	if err := b.Publish(context.Background(), "elsewhere.x", []byte(`{}`), "b"); err == nil {
		t.Fatal("a publish nothing stored was reported as success")
	}
	// Another stream captures the subject: still refused, because the
	// publish must land in FINCORE_EVENTS.
	nc, _ := nats.Connect(ns.ClientURL())
	defer nc.Close()
	js, _ := jetstream.New(nc)
	if _, err := js.CreateStream(context.Background(), jetstream.StreamConfig{Name: "OTHER", Subjects: []string{"elsewhere.>"}}); err != nil {
		t.Fatal(err)
	}
	if err := b.Publish(context.Background(), "elsewhere.x", []byte(`{}`), "c"); err == nil {
		t.Fatal("a publish stored in another stream was reported as success")
	}
}

func TestConcurrentPublishersPublishEachOnce(t *testing.T) {
	f := setup(t)
	ns := natsServer(t, 0)
	f.topUp(t, f.aliceAcct, 1_000_000)
	for i := range 19 {
		f.transfer(t, f.aliceAcct, f.bobAcct, f.alice, int64(100+i))
	}
	b := &bus{inner: connect(t, ns.ClientURL())}
	p := f.publisher(b)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { p.Run(ctx, 6, 10*time.Millisecond); close(done) }()
	deadline := time.Now().Add(20 * time.Second)
	for f.count(t, `SELECT count(*) FROM stream_messages WHERE status = 'pending'`) > 0 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	cancel()
	<-done
	if n := f.count(t, `SELECT count(*) FROM stream_messages WHERE status = 'published' AND attempts = 1`); n != 20 {
		t.Fatalf("published once: %d of 20", n)
	}
	if c := b.calls.Load(); c != 20 {
		t.Fatalf("%d publishes for 20 messages", c)
	}
	if got := len(stored(t, ns.ClientURL())); got != 20 {
		t.Fatalf("stream holds %d", got)
	}
}

func TestClaimedMessageIsHiddenWhilePublished(t *testing.T) {
	f := setup(t)
	f.topUp(t, f.aliceAcct, 1_000)
	b := &bus{block: make(chan struct{})}
	p := f.publisher(b)
	done := make(chan error, 1)
	go func() { _, err := p.ProcessOne(context.Background()); done <- err }()
	for b.calls.Load() == 0 {
		time.Sleep(5 * time.Millisecond)
	}
	if found, err := f.publisher(&bus{}).ProcessOne(context.Background()); found || err != nil {
		t.Fatalf("a second publisher claimed a leased message: %v, %v", found, err)
	}
	close(b.block)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	// The lease expires if a publisher dies: the message is claimed again.
	f.topUp(t, f.aliceAcct, 2_000)
	f.owner(t, `UPDATE stream_messages SET attempts = 1, next_attempt_at = now() - interval '1 second' WHERE status = 'pending'`)
	if found, err := f.publisher(&bus{}).ProcessOne(context.Background()); !found || err != nil {
		t.Fatalf("expired lease not reclaimed: %v, %v", found, err)
	}
}

func TestShutdownMidPublishLeavesItPending(t *testing.T) {
	f := setup(t)
	f.topUp(t, f.aliceAcct, 1_000)
	b := &bus{block: make(chan struct{})}
	var o obs
	p := f.publisher(b)
	p.Observe = o.observe
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { _, err := p.ProcessOne(ctx); done <- err }()
	for b.calls.Load() == 0 {
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if n := f.count(t, `SELECT count(*) FROM stream_messages WHERE status = 'pending' AND last_error IS NULL AND attempts = 1`); n != 1 {
		t.Fatal("shutdown recorded a failure or lost the message")
	}
	if len(o.get()) != 0 {
		t.Fatalf("a cancelled attempt was observed: %v", o.get())
	}
}

func TestBackoffAndErrorsAreRecorded(t *testing.T) {
	f := setup(t)
	f.topUp(t, f.aliceAcct, 1_000)
	b := &bus{fail: func(n int) error { return errors.New("nats: timeout \x00 " + strings.Repeat("é", 400)) }}
	p := f.publisher(b)
	for want := 1; want <= 4; want++ {
		f.owner(t, `UPDATE stream_messages SET next_attempt_at = now()`)
		if _, err := p.ProcessOne(context.Background()); err != nil {
			t.Fatal(err)
		}
		var attempts int
		var wait float64
		var lastErr string
		if err := f.db.Owner.QueryRow(context.Background(), `SELECT attempts, EXTRACT(EPOCH FROM next_attempt_at - now()), last_error FROM stream_messages`).Scan(&attempts, &wait, &lastErr); err != nil {
			t.Fatal(err)
		}
		expect := stream.DefaultBackoff(want).Seconds()
		if attempts != want || wait > expect+0.5 || wait < expect-1 {
			t.Fatalf("attempt %d: attempts %d, next in %.1fs, want about %.0fs", want, attempts, wait, expect)
		}
		if len(lastErr) > 500 || strings.Contains(lastErr, "\x00") {
			t.Fatalf("stored error not cleaned: %d bytes", len(lastErr))
		}
	}
}

func TestDefaultBackoff(t *testing.T) {
	for n, want := range map[int]time.Duration{-1: time.Second, 0: time.Second, 1: time.Second, 2: 2 * time.Second,
		6: 32 * time.Second, 7: time.Minute, 8: time.Minute, 1000: time.Minute} {
		if got := stream.DefaultBackoff(n); got != want {
			t.Errorf("DefaultBackoff(%d) = %v, want %v", n, got, want)
		}
	}
}

func TestRunPublishesUntilStopped(t *testing.T) {
	f := setup(t)
	ns := natsServer(t, 0)
	p := f.publisher(connect(t, ns.ClientURL()))
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { p.Run(ctx, 2, 20*time.Millisecond); close(done) }()
	f.topUp(t, f.aliceAcct, 1_000)
	deadline := time.Now().Add(10 * time.Second)
	for f.count(t, `SELECT count(*) FROM stream_messages WHERE status = 'published'`) == 0 {
		if time.Now().After(deadline) {
			t.Fatal("Run did not publish")
		}
		time.Sleep(20 * time.Millisecond)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not stop")
	}
}

// The worker creates the stream and the AI service's consumer at startup,
// before any payment, and keeps trying while NATS is away.
func TestPrepareCreatesStreamAndConsumerBeforeAnyPayment(t *testing.T) {
	port := freePort(t)
	b := connect(t, fmt.Sprintf("nats://127.0.0.1:%d", port))
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { b.Prepare(ctx); close(done) }()
	time.Sleep(300 * time.Millisecond) // NATS not there yet: Prepare waits
	select {
	case <-done:
		t.Fatal("Prepare returned without NATS")
	default:
	}
	ns := natsServer(t, port)
	select {
	case <-done:
	case <-time.After(20 * time.Second):
		t.Fatal("Prepare did not finish once NATS was up")
	}
	cancel()
	nc, _ := nats.Connect(ns.ClientURL())
	defer nc.Close()
	js, _ := jetstream.New(nc)
	c, err := js.Consumer(context.Background(), stream.StreamName, stream.AIConsumer.Durable)
	if err != nil {
		t.Fatalf("consumer not created: %v", err)
	}
	cfg := c.CachedInfo().Config
	if cfg.FilterSubject != "fincore.events.payment.succeeded" || cfg.AckPolicy != jetstream.AckExplicitPolicy || cfg.DeliverPolicy != jetstream.DeliverAllPolicy {
		t.Fatalf("consumer config %+v", cfg)
	}

	// Stopping ends a Prepare that is still waiting.
	b2 := connect(t, fmt.Sprintf("nats://127.0.0.1:%d", freePort(t)))
	ctx2, cancel2 := context.WithCancel(context.Background())
	done2 := make(chan struct{})
	go func() { b2.Prepare(ctx2); close(done2) }()
	cancel2()
	select {
	case <-done2:
	case <-time.After(2 * time.Second):
		t.Fatal("Prepare ignored cancellation")
	}
}
