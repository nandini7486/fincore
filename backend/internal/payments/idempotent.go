package payments

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/nandini7486/fincore/backend/internal/idempotency"
	"github.com/nandini7486/fincore/backend/internal/platform/db"
)

// ErrIdempotencyConflict: the Idempotency-Key was already used by this user
// for a different request. Nothing was written.
var ErrIdempotencyConflict = errors.New("idempotency key reused with a different request")

// Key identifies one logical request across retries: the caller's user ID,
// the client's Idempotency-Key, and a hash of what the request asks for.
type Key struct {
	UserID, Key string
	Hash        []byte
}

// Response is the stored answer to a request: the status and body the client
// received the first time, returned unchanged on every retry.
type Response struct {
	Status   int
	Body     []byte
	Replayed bool
}

// Idempotent runs one money movement exactly once per key, in a single
// transaction:
//
//  1. Set lock and statement timeouts (the claim can wait on a lock too).
//  2. Claim the key. A completed identical request is replayed; a different
//     request with the same key is ErrIdempotencyConflict. Either way nothing
//     is written.
//  3. Move the money (run). A FAILED payment is committed like a success.
//  4. Store respond's answer with the key, then commit.
//
// Any error rolls everything back, including the claim, so a retry with the
// same key is processed afresh. respond turns the payment into the answer
// the client receives; payments does not know its format.
func Idempotent(ctx context.Context, p db.TxBeginner, k Key,
	run func(tx pgx.Tx) (Payment, error),
	respond func(Payment) (status int, body []byte, err error),
) (Response, error) {
	var res Response
	err := db.WithTx(ctx, p, func(tx pgx.Tx) error {
		if err := ApplyTimeouts(ctx, tx); err != nil {
			return err
		}
		outcome, stored, err := idempotency.Claim(ctx, tx, k.UserID, k.Key, k.Hash)
		if err != nil {
			return MapDBError(err)
		}
		switch outcome {
		case idempotency.Replay:
			res = Response{Status: stored.Status, Body: stored.Body, Replayed: true}
			return errReplay
		case idempotency.Conflict:
			return ErrIdempotencyConflict
		}
		pay, err := run(tx)
		if err != nil {
			return err
		}
		if res.Status, res.Body, err = respond(pay); err != nil {
			return fmt.Errorf("build response: %w", err)
		}
		return MapDBError(idempotency.Save(ctx, tx, k.UserID, k.Key, pay.ID, res.Status, res.Body))
	})
	if errors.Is(err, errReplay) {
		return res, nil // the replay wrote nothing; its rollback is harmless
	}
	return res, err
}

var errReplay = errors.New("idempotent replay")
