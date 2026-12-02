package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nandini7486/fincore/backend/internal/accounts"
	"github.com/nandini7486/fincore/backend/internal/auth"
	"github.com/nandini7486/fincore/backend/internal/payments"
	"github.com/nandini7486/fincore/backend/internal/platform/db"
	"github.com/nandini7486/fincore/backend/internal/testutil/testdb"
	"github.com/nandini7486/fincore/backend/internal/users"
	"github.com/nandini7486/fincore/backend/internal/webhooks"
)

var binary string

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "fincore-worker-test")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	binary = filepath.Join(dir, "worker")
	if out, err := exec.Command("go", "build", "-o", binary, ".").CombinedOutput(); err != nil {
		fmt.Fprintf(os.Stderr, "build worker: %v\n%s", err, out)
		os.Exit(1)
	}
	code := m.Run()
	_ = os.RemoveAll(dir)
	os.Exit(code)
}

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func eventually(t *testing.T, what string, timeout time.Duration, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(25 * time.Millisecond)
	}
}

// The real worker binary delivers a payment's notification, deletes expired
// idempotency keys, and exits cleanly on SIGTERM.
func TestWorkerBinary(t *testing.T) {
	if testing.Short() {
		t.Skip("process test")
	}
	tdb := testdb.New(t)
	ctx := context.Background()
	count := func(sql string, args ...any) int {
		var n int
		if err := tdb.Owner.QueryRow(ctx, sql, args...).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}

	// Setup: two users, accounts, a top-up and a transfer (two events).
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
	admin := user("Admin", "admin@example.com", auth.RoleAdmin)
	alice := user("Alice", "alice@example.com", auth.RoleUser)
	bob := user("Bob", "bob@example.com", auth.RoleUser)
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
	aliceAcct, bobAcct := acct(alice), acct(bob)

	// Bob's webhook receiver (ADR 0016), reached as a dev host.
	type hook struct{ sig, body string }
	hooks := make(chan hook, 10)
	rx := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		hooks <- hook{r.Header.Get(webhooks.SignatureHeader), string(b)}
	}))
	defer rx.Close()
	var endpoint webhooks.Endpoint
	if err := db.WithTx(ctx, tdb.App, func(tx pgx.Tx) error {
		var err error
		endpoint, err = webhooks.Create(ctx, tx, bob, rx.URL+"/hooks")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	pay := func(fn func(context.Context, pgx.Tx, payments.Request) (payments.Payment, error), r payments.Request) {
		if err := db.WithTx(ctx, tdb.App, func(tx pgx.Tx) error { _, err := fn(ctx, tx, r); return err }); err != nil {
			t.Fatal(err)
		}
	}
	pay(payments.CreateTopUp, payments.Request{ReceiverID: aliceAcct, Amount: 100000, Currency: "INR", InitiatedBy: admin})

	// An expired idempotency key for the cleanup job to find.
	if _, err := tdb.Owner.Exec(ctx, `
		INSERT INTO idempotency_records (user_id, key, request_hash, expires_at)
		VALUES ($1, 'stale-key', decode(repeat('00', 32), 'hex'), now() - interval '1 hour')`, alice); err != nil {
		t.Fatal(err)
	}

	// Refresh tokens: one expired 8 days ago (past the 7-day reuse window,
	// to delete) and one expired yesterday (kept to recognise a late reuse).
	if _, err := tdb.Owner.Exec(ctx, `
		INSERT INTO refresh_tokens (user_id, family_id, token_hash, created_at, expires_at) VALUES
		  ($1, gen_random_uuid(), decode(repeat('11', 32), 'hex'), now() - interval '40 days', now() - interval '8 days'),
		  ($1, gen_random_uuid(), decode(repeat('22', 32), 'hex'), now() - interval '31 days', now() - interval '1 day')`, alice); err != nil {
		t.Fatal(err)
	}

	logs := &syncBuffer{}
	cmd := exec.Command(binary)
	cmd.Env = append(os.Environ(), "DATABASE_URL="+tdb.DSN,
		"WORKER_POLL_INTERVAL=100ms", "IDEMPOTENCY_CLEANUP_INTERVAL=200ms", "RECONCILE_INTERVAL=200ms", "METRICS_ADDR=127.0.0.1:0",
		"WEBHOOK_DEV_HOSTS=127.0.0.1")
	cmd.Stdout, cmd.Stderr = logs, logs
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	exited := make(chan struct{})
	var exitErr error
	go func() { exitErr = cmd.Wait(); close(exited) }()
	t.Cleanup(func() { _ = cmd.Process.Kill(); <-exited })

	// The pending top-up event is delivered once the worker starts.
	eventually(t, "top-up notification", 5*time.Second, func() bool {
		return count(`SELECT count(*) FROM notifications WHERE user_id = $1`, alice) == 1
	})
	// A payment made while the worker runs is picked up by polling.
	pay(payments.CreateTransfer, payments.Request{SenderID: aliceAcct, ReceiverID: bobAcct, Amount: 2500, Currency: "INR", InitiatedBy: alice})
	eventually(t, "transfer notification", 5*time.Second, func() bool {
		return count(`SELECT count(*) FROM notifications WHERE user_id = $1 AND message = 'You received ₹25.00 from Alice.'`, bob) == 1
	})
	select {
	case h := <-hooks:
		if !webhooks.Verify(endpoint.Secret, h.sig, []byte(h.body), time.Now()) ||
			!strings.Contains(h.body, `"direction":"credit"`) || !strings.Contains(h.body, `"amount":"25.00"`) {
			t.Fatalf("webhook: %s (%s)", h.body, h.sig)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("bob's webhook was not delivered")
	}
	eventually(t, "expired key cleanup", 5*time.Second, func() bool {
		return count(`SELECT count(*) FROM idempotency_records WHERE key = 'stale-key'`) == 0
	})
	eventually(t, "old refresh token cleanup", 5*time.Second, func() bool {
		return count(`SELECT count(*) FROM refresh_tokens WHERE token_hash = decode(repeat('11', 32), 'hex')`) == 0
	})
	if n := count(`SELECT count(*) FROM refresh_tokens WHERE token_hash = decode(repeat('22', 32), 'hex')`); n != 1 {
		t.Fatalf("a refresh token inside the 7-day reuse window was deleted")
	}
	if n := count(`SELECT count(*) FROM outbox_events WHERE processed_at IS NULL`); n != 0 {
		t.Fatalf("pending events = %d, want 0", n)
	}

	// The worker serves its own metrics on the internal listener.
	m := regexp.MustCompile(`"msg":"metrics listening","addr":"([^"]+)"`).FindStringSubmatch(logs.String())
	if m == nil {
		t.Fatalf("no metrics listener in logs:\n%s", logs.String())
	}
	scrape := func() string {
		res, err := http.Get("http://" + m[1] + "/metrics")
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(res.Body)
		res.Body.Close()
		return string(b)
	}
	body := scrape()
	for _, want := range []string{
		`fincore_build_info{component="worker",version="dev"} 1`,
		`fincore_outbox_events_handled_total{event_type="topup.succeeded",result="ok"} 1`,
		`fincore_outbox_events_handled_total{event_type="payment.succeeded",result="ok"} 1`,
		"fincore_outbox_pending_events 0",
		"fincore_outbox_backlog_scrape_error 0",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("worker metrics missing %q", want)
		}
	}

	// Periodic reconciliation: the books balance...
	eventually(t, "reconcile ok", 5*time.Second, func() bool { return strings.Contains(scrape(), "fincore_reconcile_ok 1") })
	// ...until someone changes a balance behind the ledger's back.
	if _, err := tdb.Owner.Exec(ctx, `UPDATE accounts SET balance = balance + 1 WHERE id = $1`, bobAcct); err != nil {
		t.Fatal(err)
	}
	eventually(t, "reconcile detects the tampered balance", 5*time.Second, func() bool {
		b := scrape()
		return strings.Contains(b, "fincore_reconcile_ok 0") && strings.Contains(b, `fincore_reconcile_problems{kind="account_mismatch"} 1`)
	})
	if !strings.Contains(logs.String(), `"msg":"RECONCILIATION FOUND PROBLEMS"`) {
		t.Errorf("imbalance not logged; logs:\n%s", logs.String())
	}

	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	select {
	case <-exited:
	case <-time.After(5 * time.Second):
		t.Fatalf("worker did not stop on SIGTERM; logs:\n%s", logs.String())
	}
	var exit *exec.ExitError
	if errors.As(exitErr, &exit) {
		t.Fatalf("worker exited with code %d; logs:\n%s", exit.ExitCode(), logs.String())
	}
	for _, want := range []string{`"msg":"worker started"`, `"msg":"deleted expired idempotency records"`, `"msg":"deleted expired refresh tokens"`, `"msg":"worker stopped"`} {
		if !strings.Contains(logs.String(), want) {
			t.Errorf("worker log missing %s; logs:\n%s", want, logs.String())
		}
	}
}
