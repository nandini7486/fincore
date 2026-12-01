package auth

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/nandini7486/fincore/backend/internal/platform/db"
)

const (
	// RefreshTokenTTL is how long an unused refresh token stays valid.
	RefreshTokenTTL = 30 * 24 * time.Hour
	refreshPrefix   = "fcr_"
)

var (
	// ErrInvalidCredentials covers unknown email, no password set and wrong
	// password alike, so the response does not reveal which emails exist.
	ErrInvalidCredentials = errors.New("invalid email or password")
	// ErrInvalidRefreshToken covers unknown, expired and revoked tokens.
	ErrInvalidRefreshToken = errors.New("invalid refresh token")
	// ErrRefreshTokenReused means an already-used refresh token was
	// presented: it was copied. Every session of the user has been ended.
	ErrRefreshTokenReused = errors.New("refresh token reused; session revoked")
)

// Tokens is what a successful login or refresh returns.
type Tokens struct {
	AccessToken      string
	AccessExpiresAt  time.Time
	RefreshToken     string
	RefreshExpiresAt time.Time
	UserID           string
	FamilyID         string
}

// Pool is what session operations need from *pgxpool.Pool.
type Pool interface {
	db.DBTX
	db.TxBeginner
}

// Login checks email and password and starts a new session (a new refresh
// token family). Every failure is ErrInvalidCredentials and costs one
// argon2id verification, whether or not the email exists.
func Login(ctx context.Context, p Pool, s *Signer, email, password string) (Tokens, error) {
	// An email PostgreSQL cannot even store (NUL, invalid UTF-8) or longer
	// than any stored one cannot match a user: same answer, same cost.
	if strings.ContainsRune(email, 0) || !utf8.ValidString(email) || len(email) > 320 {
		burnDummyHash(ctx, password)
		return Tokens{}, ErrInvalidCredentials
	}
	var userID, hash string
	var hashNull *string
	var ver int
	err := p.QueryRow(ctx,
		`SELECT id, password_hash, auth_version FROM users WHERE lower(email) = lower($1)`,
		strings.TrimSpace(email),
	).Scan(&userID, &hashNull, &ver)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && hashNull == nil) {
		burnDummyHash(ctx, password)
		return Tokens{UserID: userID}, ErrInvalidCredentials
	}
	if err != nil {
		return Tokens{}, fmt.Errorf("load user: %w", err)
	}
	hash = *hashNull
	ok, err := VerifyPassword(ctx, password, hash)
	if err != nil {
		return Tokens{}, fmt.Errorf("verify password: %w", err)
	}
	if !ok {
		return Tokens{UserID: userID}, ErrInvalidCredentials
	}
	var t Tokens
	err = db.WithTx(ctx, p, func(tx pgx.Tx) error {
		var err error
		t, err = issue(ctx, tx, s, userID, ver, "")
		return err
	})
	return t, err
}

// issue creates a refresh token in family (a new family if "") and an
// access token for the user.
func issue(ctx context.Context, tx pgx.Tx, s *Signer, userID string, ver int, family string) (Tokens, error) {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return Tokens{}, err
	}
	refresh := refreshPrefix + base64.RawURLEncoding.EncodeToString(raw)
	t := Tokens{RefreshToken: refresh, UserID: userID}
	err := tx.QueryRow(ctx, `
		INSERT INTO refresh_tokens (user_id, family_id, token_hash, expires_at)
		VALUES ($1, coalesce(nullif($2, '')::uuid, gen_random_uuid()), $3, now() + $4::interval)
		RETURNING family_id, expires_at`,
		userID, family, HashToken(refresh), fmt.Sprintf("%d seconds", int(RefreshTokenTTL.Seconds())),
	).Scan(&t.FamilyID, &t.RefreshExpiresAt)
	if err != nil {
		return Tokens{}, fmt.Errorf("insert refresh token: %w", err)
	}
	t.AccessToken, t.AccessExpiresAt, err = s.Issue(userID, ver)
	return t, err
}

// StartSession issues a new session (refresh token family + access token)
// for userID inside tx, using the user's current auth_version. Used after a
// password change, which ends every other session.
func StartSession(ctx context.Context, tx pgx.Tx, s *Signer, userID string) (Tokens, error) {
	var ver int
	if err := tx.QueryRow(ctx, `SELECT auth_version FROM users WHERE id = $1`, userID).Scan(&ver); err != nil {
		return Tokens{}, fmt.Errorf("load user: %w", err)
	}
	return issue(ctx, tx, s, userID, ver, "")
}

// Refresh exchanges a refresh token for a new access token and a new
// refresh token (rotation). The old one can never be used again: if it is
// presented a second time, it was copied, and every session of the user is
// ended (RevokeAll: all refresh tokens revoked, auth_version bumped). Only
// revoking the family would leave whoever used the stolen token first with
// a valid access token for up to 15 minutes. ErrRefreshTokenReused.
//
// Two concurrent refreshes with the same token are treated the same way:
// one succeeds, the other is a reuse and revokes the family. Strict by
// design (ADR 0007); a client must not share one refresh token.
func Refresh(ctx context.Context, p Pool, s *Signer, refresh string) (Tokens, error) {
	if !strings.HasPrefix(refresh, refreshPrefix) || len(refresh) > 100 {
		return Tokens{}, ErrInvalidRefreshToken
	}
	var t Tokens
	var outcome error
	err := db.WithTx(ctx, p, func(tx pgx.Tx) error {
		var userID, family string
		// Lock the user row first, as RevokeAll does. Without it, a logout-all
		// or password change that runs at the same moment misses the token
		// inserted here, and the session survives it.
		err := tx.QueryRow(ctx, `
			SELECT u.id FROM refresh_tokens t JOIN users u ON u.id = t.user_id
			WHERE t.token_hash = $1 FOR UPDATE OF u`, HashToken(refresh)).Scan(&userID)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("lock user: %w", err)
		}
		err = tx.QueryRow(ctx, `
			UPDATE refresh_tokens SET used_at = now()
			WHERE token_hash = $1 AND used_at IS NULL AND revoked_at IS NULL AND expires_at > now()
			RETURNING user_id, family_id`, HashToken(refresh)).Scan(&userID, &family)
		if err == nil {
			var ver int
			if err := tx.QueryRow(ctx, `SELECT auth_version FROM users WHERE id = $1`, userID).Scan(&ver); err != nil {
				return fmt.Errorf("load user: %w", err)
			}
			t, err = issue(ctx, tx, s, userID, ver, family)
			return err
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("rotate refresh token: %w", err)
		}
		// Not usable. Find out why: a used, unrevoked token is a reuse.
		var usedAt, revokedAt *time.Time
		err = tx.QueryRow(ctx, `
			SELECT user_id, family_id, used_at, revoked_at FROM refresh_tokens WHERE token_hash = $1`,
			HashToken(refresh)).Scan(&userID, &family, &usedAt, &revokedAt)
		if errors.Is(err, pgx.ErrNoRows) {
			outcome = ErrInvalidRefreshToken
			return nil
		}
		if err != nil {
			return fmt.Errorf("inspect refresh token: %w", err)
		}
		t.UserID, t.FamilyID = userID, family
		if usedAt != nil && revokedAt == nil {
			if err := RevokeAll(ctx, tx, userID); err != nil {
				return err
			}
			outcome = ErrRefreshTokenReused
			return nil // commit the revocation
		}
		outcome = ErrInvalidRefreshToken
		return nil
	})
	if err != nil {
		return Tokens{}, err
	}
	return t, outcome
}

// Logout revokes the session (family) the refresh token belongs to. It
// reports whether this call revoked anything (false for an unknown or
// already revoked session, so repeating a logout writes no more audit rows),
// but callers answer the same either way so logout is not an oracle.
func Logout(ctx context.Context, q db.DBTX, refresh string) (userID string, revoked bool, err error) {
	if !strings.HasPrefix(refresh, refreshPrefix) || len(refresh) > 100 {
		return "", false, nil
	}
	err = q.QueryRow(ctx, `
		WITH r AS (UPDATE refresh_tokens SET revoked_at = now()
		           WHERE family_id = (SELECT family_id FROM refresh_tokens WHERE token_hash = $1)
		             AND revoked_at IS NULL
		           RETURNING user_id)
		SELECT user_id FROM r LIMIT 1`, HashToken(refresh)).Scan(&userID)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("logout: %w", err)
	}
	return userID, true, nil
}

// RevokeAll ends every session of the user: all refresh tokens are revoked
// and auth_version is bumped, so outstanding access tokens stop working on
// their next request rather than when they expire.
func RevokeAll(ctx context.Context, tx pgx.Tx, userID string) error {
	if _, err := tx.Exec(ctx, `UPDATE users SET auth_version = auth_version + 1 WHERE id = $1`, userID); err != nil {
		return fmt.Errorf("bump auth version: %w", err)
	}
	if _, err := tx.Exec(ctx, `
		UPDATE refresh_tokens SET revoked_at = now() WHERE user_id = $1 AND revoked_at IS NULL`, userID); err != nil {
		return fmt.Errorf("revoke refresh tokens: %w", err)
	}
	return nil
}

// SetPassword checks the password policy (including the user's own email
// and name), stores the new hash and ends every existing session.
func SetPassword(ctx context.Context, tx pgx.Tx, userID, password string) error {
	var email, name string
	err := tx.QueryRow(ctx, `SELECT email, name FROM users WHERE id = $1`, userID).Scan(&email, &name)
	if errors.Is(err, pgx.ErrNoRows) {
		return fmt.Errorf("set password: user %s not found", userID)
	}
	if err != nil {
		return fmt.Errorf("set password: %w", err)
	}
	local, _, _ := strings.Cut(email, "@")
	if err := CheckPasswordPolicy(password, email, local, name); err != nil {
		return err
	}
	hash, err := HashPassword(ctx, password)
	if err != nil {
		return err
	}
	tag, err := tx.Exec(ctx, `UPDATE users SET password_hash = $2 WHERE id = $1`, userID, hash)
	if err != nil {
		return fmt.Errorf("set password: %w", err)
	}
	if tag.RowsAffected() != 1 {
		return fmt.Errorf("set password: user %s not found", userID)
	}
	return RevokeAll(ctx, tx, userID)
}

// LookupByAccessToken verifies a JWT access token and loads its user. A
// token whose "ver" no longer matches users.auth_version (logout-all,
// password change) is ErrUnknownToken.
func LookupByAccessToken(ctx context.Context, q db.DBTX, s *Signer, token string) (Identity, error) {
	if s == nil {
		return Identity{}, ErrUnknownToken
	}
	userID, ver, err := s.Verify(token)
	if err != nil {
		return Identity{}, ErrUnknownToken
	}
	var id Identity
	var current int
	err = q.QueryRow(ctx, `SELECT id, name, email, role, auth_version FROM users WHERE id = $1`, userID).
		Scan(&id.UserID, &id.Name, &id.Email, &id.Role, &current)
	if errors.Is(err, pgx.ErrNoRows) {
		return Identity{}, ErrUnknownToken
	}
	if err != nil {
		return Identity{}, fmt.Errorf("lookup user: %w", err)
	}
	if current != ver {
		return Identity{}, ErrUnknownToken
	}
	id.AuthMethod = AuthAccessToken
	return id, nil
}

// DeleteExpiredRefreshTokens removes refresh tokens that expired more than
// keep ago (kept a while so a late reuse is still recognised as one).
func DeleteExpiredRefreshTokens(ctx context.Context, q db.DBTX, keep time.Duration) (int64, error) {
	tag, err := q.Exec(ctx, `DELETE FROM refresh_tokens WHERE expires_at < now() - $1::interval`,
		fmt.Sprintf("%d seconds", int(keep.Seconds())))
	if err != nil {
		return 0, fmt.Errorf("delete expired refresh tokens: %w", err)
	}
	return tag.RowsAffected(), nil
}
