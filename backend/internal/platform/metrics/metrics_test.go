package metrics_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"

	"github.com/nandini7486/fincore/backend/internal/outbox"
	"github.com/nandini7486/fincore/backend/internal/platform/db"
	"github.com/nandini7486/fincore/backend/internal/platform/metrics"
	"github.com/nandini7486/fincore/backend/internal/testutil/testdb"
)

// Worker metrics: handler results are counted, and the backlog gauges read
// the real outbox table, so a failing event shows as pending and failing.
func TestOutboxMetrics(t *testing.T) {
	tdb := testdb.New(t)
	ctx := context.Background()
	reg := prometheus.NewRegistry()
	om := metrics.NewOutbox(reg, tdb.App)

	write := func(typ string) {
		if err := db.WithTx(ctx, tdb.App, func(tx pgx.Tx) error {
			return outbox.Write(ctx, tx, typ, "00000000-0000-4000-8000-000000000001", map[string]int{"n": 1})
		}); err != nil {
			t.Fatal(err)
		}
	}
	backlog := `
# HELP fincore_outbox_failing_events Pending events whose last attempt failed.
# TYPE fincore_outbox_failing_events gauge
fincore_outbox_failing_events %d
# HELP fincore_outbox_pending_events Events not yet processed (including those waiting for a retry).
# TYPE fincore_outbox_pending_events gauge
fincore_outbox_pending_events %d
# HELP fincore_outbox_backlog_scrape_error 1 if the backlog query failed during this scrape.
# TYPE fincore_outbox_backlog_scrape_error gauge
fincore_outbox_backlog_scrape_error 0
`
	check := func(pending, failing int) {
		t.Helper()
		exp := fmt.Sprintf(backlog, failing, pending)
		if err := testutil.GatherAndCompare(reg, strings.NewReader(exp),
			"fincore_outbox_pending_events", "fincore_outbox_failing_events", "fincore_outbox_backlog_scrape_error"); err != nil {
			t.Fatal(err)
		}
	}

	check(0, 0)
	write("good")
	write("good")
	write("bad")
	check(3, 0)

	w := &outbox.Worker{
		DB: tdb.App,
		Handlers: map[string]outbox.Handler{
			"good": func(context.Context, pgx.Tx, outbox.Event) error { return nil },
			"bad":  func(context.Context, pgx.Tx, outbox.Event) error { return errors.New("boom") },
		},
		Observe: om.Observe,
	}
	if _, err := w.Drain(ctx); err != nil {
		t.Fatal(err)
	}
	check(1, 1) // the bad event waits for a retry

	want := `
# HELP fincore_outbox_events_handled_total Outbox events handed to a handler, by event type and result (ok or error).
# TYPE fincore_outbox_events_handled_total counter
fincore_outbox_events_handled_total{event_type="bad",result="error"} 1
fincore_outbox_events_handled_total{event_type="good",result="ok"} 2
`
	if err := testutil.GatherAndCompare(reg, strings.NewReader(want), "fincore_outbox_events_handled_total"); err != nil {
		t.Fatal(err)
	}

	// The oldest pending event's age is reported; it is the lag signal.
	if _, err := tdb.Owner.Exec(ctx, `UPDATE outbox_events SET created_at = now() - interval '90 seconds' WHERE processed_at IS NULL`); err != nil {
		t.Fatal(err)
	}
	if age := value(t, reg, "fincore_outbox_oldest_pending_age_seconds"); age < 89 || age > 120 {
		t.Fatalf("oldest pending age = %v, want about 90", age)
	}

	// If the database is unreachable the scrape still succeeds and says so.
	tdb.App.Close()
	if v := value(t, reg, "fincore_outbox_backlog_scrape_error"); v != 1 {
		t.Fatalf("scrape error with a closed pool = %v, want 1", v)
	}
}

func TestPoolMetricsAndHandler(t *testing.T) {
	tdb := testdb.New(t)
	reg := metrics.NewRegistry("api")
	metrics.RegisterPool(reg, tdb.App)
	if err := tdb.App.Ping(context.Background()); err != nil {
		t.Fatal(err)
	}

	srv := httptest.NewServer(metrics.Handler(reg))
	defer srv.Close()
	res, err := http.Get(srv.URL + "/metrics")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("GET /metrics = %d", res.StatusCode)
	}
	for _, want := range []string{
		`fincore_build_info{component="api",version="dev"} 1`,
		fmt.Sprintf("fincore_db_pool_max_conns %d", tdb.App.Stat().MaxConns()),
		"fincore_db_pool_acquires_total ",
		"fincore_db_pool_acquire_wait_seconds_total ",
		"go_goroutines ",
		"process_resident_memory_bytes ",
	} {
		if !strings.Contains(string(body), want) {
			t.Errorf("metrics output missing %q", want)
		}
	}
	// Only /metrics is served on the internal listener.
	if res, err := http.Get(srv.URL + "/api/v1/me"); err != nil || res.StatusCode != http.StatusNotFound {
		t.Fatalf("other path on metrics listener: %v %v", res.StatusCode, err)
	}
}

func TestServe(t *testing.T) {
	stop, err := metrics.Serve("", prometheus.NewRegistry())
	if err != nil {
		t.Fatalf("empty addr should disable, got %v", err)
	}
	stop()
	if _, err := metrics.Serve("127.0.0.1:not-a-port", prometheus.NewRegistry()); err == nil {
		t.Fatal("a bad address must fail at startup")
	}
}

func value(t *testing.T, reg *prometheus.Registry, name string) float64 {
	t.Helper()
	mfs, err := reg.Gather()
	if err != nil {
		t.Fatal(err)
	}
	for _, mf := range mfs {
		if mf.GetName() == name {
			return mf.GetMetric()[0].GetGauge().GetValue()
		}
	}
	t.Fatalf("metric %s not found", name)
	return 0
}

func TestReconcileMetrics(t *testing.T) {
	reg := prometheus.NewRegistry()
	r := metrics.NewReconcile(reg)
	now := time.Unix(1_700_000_000, 0)

	r.Observe(true, 0, 0, 0, nil, 120*time.Millisecond, now)
	if v := value(t, reg, "fincore_reconcile_ok"); v != 1 {
		t.Fatalf("ok after a balanced run = %v", v)
	}
	if v := value(t, reg, "fincore_reconcile_last_success_timestamp_seconds"); v != float64(now.Unix()) {
		t.Fatalf("last success = %v", v)
	}

	r.Observe(false, 2, 1, -500, nil, time.Second, now.Add(time.Minute))
	want := `
# HELP fincore_reconcile_problems Problems found by the last completed reconciliation, by kind.
# TYPE fincore_reconcile_problems gauge
fincore_reconcile_problems{kind="account_mismatch"} 2
fincore_reconcile_problems{kind="payment"} 1
`
	if err := testutil.GatherAndCompare(reg, strings.NewReader(want), "fincore_reconcile_problems"); err != nil {
		t.Fatal(err)
	}
	if value(t, reg, "fincore_reconcile_ok") != 0 || value(t, reg, "fincore_reconcile_ledger_sum_minor") != -500 {
		t.Fatal("imbalance not reflected")
	}

	// A run that cannot complete keeps the last verdict and does not move
	// last_success: an outage is not evidence about the books.
	r.Observe(true, 0, 0, 0, errors.New("db down"), time.Second, now.Add(2*time.Minute))
	if value(t, reg, "fincore_reconcile_ok") != 0 {
		t.Fatal("a failed run changed the verdict")
	}
	if v := value(t, reg, "fincore_reconcile_last_success_timestamp_seconds"); v != float64(now.Add(time.Minute).Unix()) {
		t.Fatalf("a failed run moved last success to %v", v)
	}
	if v := value(t, reg, "fincore_reconcile_last_run_timestamp_seconds"); v != float64(now.Add(2*time.Minute).Unix()) {
		t.Fatalf("last run = %v", v)
	}
	if testutil.ToFloat64(counterNamed(t, reg, "fincore_reconcile_errors_total")) != 1 {
		t.Fatal("error not counted")
	}
}

func counterNamed(t *testing.T, reg *prometheus.Registry, name string) prometheus.Collector {
	t.Helper()
	mfs, _ := reg.Gather()
	for _, mf := range mfs {
		if mf.GetName() == name {
			v := mf.GetMetric()[0].GetCounter().GetValue()
			return prometheus.NewGaugeFunc(prometheus.GaugeOpts{Name: "x", Help: "x"}, func() float64 { return v })
		}
	}
	t.Fatalf("%s not found", name)
	return nil
}

// Webhook gauges read the real table: a delivery waiting for its retry is
// pending but not overdue; one due minutes ago and never picked up is
// overdue (the senders are stuck); a failed one is neither.
func TestWebhookMetrics(t *testing.T) {
	tdb := testdb.New(t)
	ctx := context.Background()
	reg := prometheus.NewRegistry()
	wm := metrics.NewWebhooks(reg, tdb.App)
	exec := func(sql string) {
		t.Helper()
		if _, err := tdb.Owner.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO users (name, email, role, api_token_hash) VALUES ('W', 'w@example.com', 'USER', decode(repeat('ab', 32), 'hex'))`)
	exec(`INSERT INTO webhook_endpoints (user_id, url, secret)
		SELECT id, 'https://w.example.com/', 'whsec_' || repeat('a', 43) FROM users`)
	exec(`INSERT INTO outbox_events (event_type, aggregate_id, payload) VALUES ('topup.succeeded', gen_random_uuid(), '{}')`)
	check := func(pending, overdue float64) {
		t.Helper()
		if p := value(t, reg, "fincore_webhook_pending_deliveries"); p != pending {
			t.Errorf("pending = %v, want %v", p, pending)
		}
		if o := value(t, reg, "fincore_webhook_overdue_deliveries"); o != overdue {
			t.Errorf("overdue = %v, want %v", o, overdue)
		}
		if e := value(t, reg, "fincore_webhook_backlog_scrape_error"); e != 0 {
			t.Errorf("scrape error = %v", e)
		}
	}
	check(0, 0)
	exec(`INSERT INTO webhook_deliveries (endpoint_id, event_id, direction, event_type, body)
		SELECT w.id, e.id, 'credit', e.event_type, '{}' FROM webhook_endpoints w, outbox_events e`)
	check(1, 0) // due now: not overdue yet
	exec(`UPDATE webhook_deliveries SET next_attempt_at = now() + interval '1 hour'`)
	check(1, 0) // waiting for a retry: the receiver's problem, not ours
	exec(`UPDATE webhook_deliveries SET next_attempt_at = now() - interval '3 minutes'`)
	check(1, 1) // due 3 minutes ago and never picked up
	exec(`UPDATE webhook_deliveries SET status = 'failed'`)
	check(0, 0)

	wm.Observe("delivered", 50*time.Millisecond)
	want := `
# HELP fincore_webhook_deliveries_total Webhook delivery attempts, by result: delivered, retry (will be tried again) or failed (given up).
# TYPE fincore_webhook_deliveries_total counter
fincore_webhook_deliveries_total{result="delivered"} 1
fincore_webhook_deliveries_total{result="failed"} 0
fincore_webhook_deliveries_total{result="retry"} 0
`
	if err := testutil.GatherAndCompare(reg, strings.NewReader(want), "fincore_webhook_deliveries_total"); err != nil {
		t.Fatal(err)
	}
}

func TestEmailMetrics(t *testing.T) {
	tdb := testdb.New(t)
	ctx := context.Background()
	reg := prometheus.NewRegistry()
	em := metrics.NewEmail(reg, tdb.App)
	exec := func(sql string) {
		t.Helper()
		if _, err := tdb.Owner.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO users (name, email, role, api_token_hash) VALUES ('E', 'e@example.com', 'USER', decode(repeat('ab', 32), 'hex'))`)
	exec(`INSERT INTO outbox_events (event_type, aggregate_id, payload) VALUES ('topup.succeeded', gen_random_uuid(), '{}')`)
	check := func(pending, overdue float64) {
		t.Helper()
		if p := value(t, reg, "fincore_email_pending_messages"); p != pending {
			t.Errorf("pending = %v, want %v", p, pending)
		}
		if o := value(t, reg, "fincore_email_overdue_messages"); o != overdue {
			t.Errorf("overdue = %v, want %v", o, overdue)
		}
		if e := value(t, reg, "fincore_email_backlog_scrape_error"); e != 0 {
			t.Errorf("scrape error = %v", e)
		}
	}
	check(0, 0)
	exec(`INSERT INTO email_messages (user_id, event_id, kind, to_address, subject, body)
		SELECT u.id, e.id, 'topup.received', 'e@example.com', 's', 'b' FROM users u, outbox_events e`)
	check(1, 0) // due now: not overdue yet
	exec(`UPDATE email_messages SET next_attempt_at = now() + interval '1 hour'`)
	check(1, 0) // waiting for a retry: the mail server's problem
	exec(`UPDATE email_messages SET next_attempt_at = now() - interval '3 minutes'`)
	check(1, 1) // due 3 minutes ago and never picked up: senders stuck
	exec(`UPDATE email_messages SET status = 'sent', sent_at = now()`)
	check(0, 0)

	em.Observe("sent", 50*time.Millisecond)
	want := `
# HELP fincore_email_messages_total Email sending attempts, by result: sent, retry (will be tried again) or failed (given up or refused).
# TYPE fincore_email_messages_total counter
fincore_email_messages_total{result="failed"} 0
fincore_email_messages_total{result="retry"} 0
fincore_email_messages_total{result="sent"} 1
`
	if err := testutil.GatherAndCompare(reg, strings.NewReader(want), "fincore_email_messages_total"); err != nil {
		t.Fatal(err)
	}
}

func TestStreamMetrics(t *testing.T) {
	tdb := testdb.New(t)
	ctx := context.Background()
	reg := prometheus.NewRegistry()
	connected := false
	sm := metrics.NewStream(reg, tdb.App, func() bool { return connected })
	exec := func(sql string) {
		t.Helper()
		if _, err := tdb.Owner.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	check := func(pending, minOldest, maxOldest, conn float64) {
		t.Helper()
		if p := value(t, reg, "fincore_stream_pending_messages"); p != pending {
			t.Errorf("pending = %v, want %v", p, pending)
		}
		if o := value(t, reg, "fincore_stream_oldest_pending_seconds"); o < minOldest || o > maxOldest {
			t.Errorf("oldest = %v, want %v..%v", o, minOldest, maxOldest)
		}
		if c := value(t, reg, "fincore_stream_connected"); c != conn {
			t.Errorf("connected = %v, want %v", c, conn)
		}
		if e := value(t, reg, "fincore_stream_backlog_scrape_error"); e != 0 {
			t.Errorf("scrape error = %v", e)
		}
	}
	check(0, 0, 0, 0)
	connected = true
	exec(`INSERT INTO outbox_events (event_type, aggregate_id, payload) SELECT 'payment.succeeded', gen_random_uuid(), '{}' FROM generate_series(1, 3)`)
	exec(`INSERT INTO stream_messages (event_id, subject, payload, created_at)
		SELECT id, 'fincore.events.payment.succeeded', '{}', now() - interval '10 minutes' FROM outbox_events`)
	check(3, 599, 620, 1) // the oldest waited 10 minutes
	exec(`UPDATE stream_messages SET status = 'published', published_at = now()
		WHERE event_id IN (SELECT event_id FROM stream_messages LIMIT 2)`)
	exec(`UPDATE stream_messages SET created_at = now() - interval '30 seconds' WHERE status = 'pending'`)
	check(1, 29, 40, 1) // published ones no longer count
	exec(`UPDATE stream_messages SET status = 'published', published_at = now()`)
	check(0, 0, 0, 1)

	sm.Observe("published", 2*time.Millisecond)
	sm.Observe("retry", time.Second)
	sm.Observe("published", time.Millisecond)
	want := `
# HELP fincore_stream_publish_total Attempts to publish a payment event to NATS, by result: published or retry.
# TYPE fincore_stream_publish_total counter
fincore_stream_publish_total{result="published"} 2
fincore_stream_publish_total{result="retry"} 1
`
	if err := testutil.GatherAndCompare(reg, strings.NewReader(want), "fincore_stream_publish_total"); err != nil {
		t.Fatal(err)
	}
}
