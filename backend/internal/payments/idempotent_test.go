package payments_test

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/nandini7486/fincore/backend/internal/auth"
	"github.com/nandini7486/fincore/backend/internal/idempotency"
	"github.com/nandini7486/fincore/backend/internal/payments"
)

func TestIdempotentRunsOncePerKey(t *testing.T) {
	f := setup(t)
	alice := f.user("alice@example.com", auth.RoleUser)
	bob := f.user("bob@example.com", auth.RoleUser)
	aliceAcct, bobAcct := f.account(alice), f.account(bob)
	f.topUp(aliceAcct, 1000)
	ctx := context.Background()

	responds := 0
	respond := func(p payments.Payment) (int, []byte, error) {
		responds++
		return 201, []byte(`{"id":"` + p.ID + `","status":"` + p.Status + `"}`), nil
	}
	transfer := func(amount int64) func(pgx.Tx) (payments.Payment, error) {
		return func(tx pgx.Tx) (payments.Payment, error) {
			return payments.CreateTransfer(ctx, tx, payments.Request{
				SenderID: aliceAcct, ReceiverID: bobAcct, Amount: amount, Currency: "INR", InitiatedBy: alice})
		}
	}
	key := payments.Key{UserID: alice, Key: "k1", Hash: idempotency.Hash("t", "100")}

	first, err := payments.Idempotent(ctx, f.db.App, key, transfer(100), respond)
	if err != nil || first.Replayed || first.Status != 201 {
		t.Fatalf("first = %+v, %v", first, err)
	}
	again, err := payments.Idempotent(ctx, f.db.App, key, transfer(100), respond)
	if err != nil || !again.Replayed || !sameJSON(t, again.Body, first.Body) || responds != 1 {
		t.Fatalf("retry = %+v, %v (respond called %d times)", again, err, responds)
	}
	if b := f.balance(bobAcct); b != 100 {
		t.Fatalf("bob = %d after a retry, want 100 (moved once)", b)
	}

	// Same key, different request: refused, nothing written.
	other := payments.Key{UserID: alice, Key: "k1", Hash: idempotency.Hash("t", "200")}
	if _, err := payments.Idempotent(ctx, f.db.App, other, transfer(200), respond); !errors.Is(err, payments.ErrIdempotencyConflict) {
		t.Fatalf("different request with the same key = %v, want ErrIdempotencyConflict", err)
	}

	// A failure rolls back the claim too, so the same key works afterwards.
	boom := errors.New("boom")
	k2 := payments.Key{UserID: alice, Key: "k2", Hash: idempotency.Hash("t", "50")}
	if _, err := payments.Idempotent(ctx, f.db.App, k2, transfer(50), func(payments.Payment) (int, []byte, error) {
		return 0, nil, boom
	}); !errors.Is(err, boom) {
		t.Fatalf("respond error = %v", err)
	}
	if b := f.balance(bobAcct); b != 100 {
		t.Fatalf("bob = %d after a rolled-back request, want 100", b)
	}
	if res, err := payments.Idempotent(ctx, f.db.App, k2, transfer(50), respond); err != nil || res.Replayed {
		t.Fatalf("retry after rollback = %+v, %v; want a fresh run", res, err)
	}

	// A FAILED payment is committed and replayed like a success.
	k3 := payments.Key{UserID: alice, Key: "k3", Hash: idempotency.Hash("t", "big")}
	failed, err := payments.Idempotent(ctx, f.db.App, k3, transfer(1_000_000), respond)
	replayed, err2 := payments.Idempotent(ctx, f.db.App, k3, transfer(1_000_000), respond)
	if err != nil || err2 != nil || !replayed.Replayed || !sameJSON(t, replayed.Body, failed.Body) {
		t.Fatalf("failed payment: %+v %v / %+v %v", failed, err, replayed, err2)
	}
}

// sameJSON compares two bodies as JSON: the stored copy is jsonb, which
// normalises spacing.
func sameJSON(t *testing.T, a, b []byte) bool {
	t.Helper()
	var x, y any
	if err := json.Unmarshal(a, &x); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, &y); err != nil {
		t.Fatal(err)
	}
	return reflect.DeepEqual(x, y)
}
