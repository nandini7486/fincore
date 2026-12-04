package auth

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nandini7486/fincore/backend/internal/audit"
	"github.com/nandini7486/fincore/backend/internal/outbox"
	"github.com/nandini7486/fincore/backend/internal/platform/db"
)

var (
	ErrPasswordNotSet              = errors.New("account has no password")
	ErrWrongCurrentPassword        = errors.New("current password is incorrect")
	ErrPasswordUnchanged           = errors.New("new password equals the current one")
	ErrPasswordChangedConcurrently = errors.New("password changed concurrently")
)

// ChangePassword checks the user's current password, sets the new one (which
// ends every session) and, if s is not nil, starts a fresh session for the
// caller. Both outcomes are audited; ip is recorded with them.
//
// The slow password check runs outside the transaction. The transaction then
// locks the user row and makes sure the hash is still the one checked, so two
// concurrent changes cannot both win.
func ChangePassword(ctx context.Context, p db.Pool, s *Signer, userID, ip, current, next string) (Tokens, error) {
	var hash *string
	if err := p.QueryRow(ctx, `SELECT password_hash FROM users WHERE id = $1`, userID).Scan(&hash); err != nil {
		return Tokens{}, fmt.Errorf("load password: %w", err)
	}
	if hash == nil {
		return Tokens{}, ErrPasswordNotSet
	}
	ok, err := VerifyPassword(ctx, current, *hash)
	if err != nil {
		return Tokens{}, err
	}
	if !ok {
		audit.WriteBestEffort(ctx, p, audit.Entry{
			ActorUserID: &userID, Action: "user.password_change", Outcome: audit.Failure, IPAddress: ip,
			Details: map[string]any{"reason": "wrong_current_password"},
		})
		return Tokens{}, ErrWrongCurrentPassword
	}
	if NormalizePassword(next) == NormalizePassword(current) {
		return Tokens{}, ErrPasswordUnchanged
	}

	var t Tokens
	err = db.WithTx(ctx, p, func(tx pgx.Tx) error {
		var locked *string
		if err := tx.QueryRow(ctx, `SELECT password_hash FROM users WHERE id = $1 FOR UPDATE`, userID).Scan(&locked); err != nil {
			return fmt.Errorf("lock user: %w", err)
		}
		if locked == nil || *locked != *hash {
			return ErrPasswordChangedConcurrently
		}
		if err := SetPassword(ctx, tx, userID, next); err != nil {
			return err
		}
		if err := audit.Write(ctx, tx, audit.Entry{
			ActorUserID: &userID, Action: "user.password_change", Outcome: audit.Success, IPAddress: ip,
			ResourceType: "user", ResourceID: userID,
		}); err != nil {
			return err
		}
		// Emailed (ADR 0017): if it was not the user, they learn of it.
		if err := outbox.Write(ctx, tx, outbox.PasswordChanged, userID, outbox.SecurityEvent{
			UserID: userID, At: time.Now().UTC()}); err != nil {
			return err
		}
		if s == nil {
			return nil
		}
		var err error
		t, err = StartSession(ctx, tx, s, userID)
		return err
	})
	if err != nil {
		return Tokens{}, err
	}
	return t, nil
}
