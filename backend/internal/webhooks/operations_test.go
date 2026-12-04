package webhooks_test

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nandini7486/fincore/backend/internal/platform/cursor"
	"github.com/nandini7486/fincore/backend/internal/platform/db"
	"github.com/nandini7486/fincore/backend/internal/webhooks"
)

func (f *fixture) inTx(t *testing.T, fn func(tx pgx.Tx) error) error {
	t.Helper()
	return db.WithTx(context.Background(), f.db.App, fn)
}

func (f *fixture) rotate(t *testing.T, user, id string) webhooks.Endpoint {
	t.Helper()
	var e webhooks.Endpoint
	if err := f.inTx(t, func(tx pgx.Tx) error {
		var err error
		e, err = webhooks.RotateSecret(context.Background(), tx, user, id)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return e
}

func (f *fixture) retry(t *testing.T, user, endpoint, delivery string) error {
	t.Helper()
	return f.inTx(t, func(tx pgx.Tx) error {
		return webhooks.Retry(context.Background(), tx, user, endpoint, delivery)
	})
}

// After a rotation both secrets sign for 24 hours, so a receiver still on
// the old secret keeps accepting; then only the new one does.
func TestRotationSignsWithBothSecretsForADay(t *testing.T) {
	f := setup(t)
	rx := newReceiver(t, nil)
	old := f.register(t, f.alice, rx.URL)
	rotated := f.rotate(t, f.alice, old.ID)
	if rotated.Secret == old.Secret || rotated.URL != old.URL {
		t.Fatalf("rotation: %+v", rotated)
	}
	f.topUp(t, f.aliceAcct, 100)
	f.sendAll(t)
	r := rx.requests()[0]
	if strings.Count(r.signature, "v1=") != 2 {
		t.Fatalf("signature header %q, want two v1 values", r.signature)
	}
	for name, secret := range map[string]string{"old": old.Secret, "new": rotated.Secret} {
		if !webhooks.Verify(secret, r.signature, r.body, time.Now()) {
			t.Errorf("a receiver with the %s secret refuses the message", name)
		}
	}

	f.owner(t, `UPDATE webhook_endpoints SET previous_secret_expires_at = now() - interval '1 second'`)
	f.topUp(t, f.aliceAcct, 100)
	f.sendAll(t)
	r = rx.requests()[1]
	if strings.Count(r.signature, "v1=") != 1 || webhooks.Verify(old.Secret, r.signature, r.body, time.Now()) {
		t.Fatalf("the old secret still signs after the overlap: %q", r.signature)
	}
	if !webhooks.Verify(rotated.Secret, r.signature, r.body, time.Now()) {
		t.Fatal("the new secret does not sign")
	}
}

// Concurrent rotations each get a distinct secret, and the endpoint ends
// with the last one current and the one before it as previous.
func TestConcurrentRotationsLoseNothing(t *testing.T) {
	f := setup(t)
	ep := f.register(t, f.alice, "https://alice.example.com/")
	got := make(chan string, 10)
	var wg sync.WaitGroup
	for range 10 {
		wg.Add(1)
		go func() { defer wg.Done(); got <- f.rotate(t, f.alice, ep.ID).Secret }()
	}
	wg.Wait()
	close(got)
	seen := map[string]bool{ep.Secret: true}
	for s := range got {
		if seen[s] {
			t.Fatalf("secret %s issued twice", s)
		}
		seen[s] = true
	}
	var cur, prev string
	if err := f.db.Owner.QueryRow(context.Background(),
		`SELECT secret, previous_secret FROM webhook_endpoints`).Scan(&cur, &prev); err != nil {
		t.Fatal(err)
	}
	if !seen[cur] || !seen[prev] || cur == prev || prev == ep.Secret {
		t.Fatalf("current %s, previous %s: not two of the issued secrets", cur, prev)
	}
}

func TestRotationAndRetryAreOwnerScoped(t *testing.T) {
	f := setup(t)
	ep := f.register(t, f.alice, "https://alice.example.com/")
	err := f.inTx(t, func(tx pgx.Tx) error {
		_, err := webhooks.RotateSecret(context.Background(), tx, f.bob, ep.ID)
		return err
	})
	if !errors.Is(err, webhooks.ErrNotOwner) {
		t.Fatalf("bob rotating alice's secret: %v", err)
	}
	if err := f.retry(t, f.bob, ep.ID, "00000000-0000-4000-8000-000000000000"); !errors.Is(err, webhooks.ErrNotOwner) {
		t.Fatalf("bob resending on alice's endpoint: %v", err)
	}
	if _, _, err := webhooks.ListDeliveries(context.Background(), f.db.App, f.bob, ep.ID, nil, 10); !errors.Is(err, webhooks.ErrNotOwner) {
		t.Fatalf("bob reading alice's log: %v", err)
	}
	if err := f.inTx(t, func(tx pgx.Tx) error { return webhooks.Delete(context.Background(), tx, f.alice, ep.ID) }); err != nil {
		t.Fatal(err)
	}
	err = f.inTx(t, func(tx pgx.Tx) error {
		_, err := webhooks.RotateSecret(context.Background(), tx, f.alice, ep.ID)
		return err
	})
	if !errors.Is(err, webhooks.ErrEndpointRemoved) {
		t.Fatalf("rotating a removed endpoint: %v", err)
	}
}

// A delivery that gave up can be resent once the receiver is fixed: same id
// and body, and a fresh 24-hour window (it does not give up at once).
func TestResendAFailedDelivery(t *testing.T) {
	f := setup(t)
	var healthy atomic.Bool
	rx := newReceiver(t, func(int) int {
		if healthy.Load() {
			return http.StatusOK
		}
		return http.StatusBadGateway
	})
	ep := f.register(t, f.alice, rx.URL)
	f.topUp(t, f.aliceAcct, 100)
	f.sendAll(t)
	f.owner(t, `UPDATE webhook_deliveries SET window_start = now() - interval '25 hours', next_attempt_at = now()`)
	f.sendAll(t)
	var id string
	if err := f.db.Owner.QueryRow(context.Background(), `SELECT id FROM webhook_deliveries WHERE status = 'failed'`).Scan(&id); err != nil {
		t.Fatalf("not given up: %v", err)
	}

	// Resent while the receiver is still down: retried, not failed at once.
	if err := f.retry(t, f.alice, ep.ID, id); err != nil {
		t.Fatal(err)
	}
	f.sendAll(t)
	if n := f.count(t, `SELECT count(*) FROM webhook_deliveries WHERE status = 'pending' AND window_start > now() - interval '1 minute'`); n != 1 {
		t.Fatal("a resent delivery gave up on its first failure: the window was not renewed")
	}

	healthy.Store(true)
	f.owner(t, `UPDATE webhook_deliveries SET next_attempt_at = now()`)
	f.sendAll(t)
	got := rx.requests()
	if len(got) != 4 {
		t.Fatalf("%d requests, want 4", len(got))
	}
	for _, r := range got[1:] {
		if r.id != got[0].id || string(r.body) != string(got[0].body) {
			t.Fatal("the resent message differs from the original")
		}
	}
	if err := f.retry(t, f.alice, ep.ID, id); !errors.Is(err, webhooks.ErrNotFailed) {
		t.Fatalf("resending a delivered message: %v", err)
	}
	// A delivery of another endpoint, named through this one, is not found.
	other := f.register(t, f.alice, rx.URL)
	if err := f.retry(t, f.alice, other.ID, id); !errors.Is(err, webhooks.ErrDeliveryNotFound) {
		t.Fatalf("delivery through the wrong endpoint: %v", err)
	}
}

// The log pages newest first without gaps or repeats, survives removal of
// the endpoint, and shows only that endpoint's deliveries.
func TestDeliveryLogPages(t *testing.T) {
	f := setup(t)
	rx := newReceiver(t, nil)
	ep := f.register(t, f.alice, rx.URL)
	bobEP := f.register(t, f.bob, rx.URL)
	f.topUp(t, f.aliceAcct, 10_000)
	var payments []string
	for range 4 {
		payments = append(payments, f.transfer(t, f.aliceAcct, f.bobAcct, f.alice, 100).ID)
	}
	f.sendAll(t)
	if err := f.inTx(t, func(tx pgx.Tx) error { return webhooks.Delete(context.Background(), tx, f.alice, ep.ID) }); err != nil {
		t.Fatal(err)
	}
	readAll := func() []webhooks.Delivery {
		t.Helper()
		var all []webhooks.Delivery
		var after *cursor.Cursor
		for pages := 0; ; pages++ {
			page, next, err := webhooks.ListDeliveries(context.Background(), f.db.App, f.alice, ep.ID, after, 2)
			if err != nil {
				t.Fatal(err)
			}
			all = append(all, page...)
			if next == nil {
				return all
			}
			if pages > 5 {
				t.Fatal("paging does not end")
			}
			after = next
		}
	}
	all := readAll()
	if len(all) != 5 { // the top-up credit and four debits
		t.Fatalf("%d deliveries, want 5", len(all))
	}
	seen := map[string]bool{}
	for i, d := range all {
		if seen[d.ID] {
			t.Fatalf("delivery %s listed twice", d.ID)
		}
		seen[d.ID] = true
		if i > 0 && d.CreatedAt.After(all[i-1].CreatedAt) {
			t.Fatal("not newest first")
		}
		if d.Status != "delivered" || d.Attempts != 1 || d.LastStatusCode == nil || *d.LastStatusCode != 200 || d.DeliveredAt == nil || d.NextAttemptAt != nil {
			t.Fatalf("delivery %+v", d)
		}
	}
	if all[0].PaymentID != payments[3] || all[0].Direction != "debit" || all[4].EventType != "topup.succeeded" {
		t.Fatalf("newest %+v, oldest %+v", all[0], all[4])
	}
	// Rows written in one transaction share created_at (now() is the
	// transaction's start). Paging must still list each once, by id.
	f.owner(t, `UPDATE webhook_deliveries SET created_at = '2026-12-01T10:00:00Z' WHERE endpoint_id = $1`, ep.ID)
	tied := readAll()
	if len(tied) != 5 {
		t.Fatalf("with equal created_at: %d deliveries, want 5", len(tied))
	}
	ids := map[string]bool{}
	for i, d := range tied {
		if ids[d.ID] || (i > 0 && d.ID > tied[i-1].ID) {
			t.Fatalf("with equal created_at: %v not listed once each, by id descending", tied)
		}
		ids[d.ID] = true
	}
	bob, _, err := webhooks.ListDeliveries(context.Background(), f.db.App, f.bob, bobEP.ID, nil, 100)
	if err != nil || len(bob) != 4 {
		t.Fatalf("bob's log: %d, %v", len(bob), err)
	}
	for _, d := range bob {
		if d.Direction != "credit" {
			t.Fatal("bob's log shows alice's side")
		}
	}
}
