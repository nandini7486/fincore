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

	"github.com/nandini7486/fincore/backend/internal/outbox"
	"github.com/nandini7486/fincore/backend/internal/platform/db"
)

const (
	// RefreshTokenTTL is how long a session lasts after sign-in. Refreshing
	// does not extend it: every token of a session expires at the same time.
	RefreshTokenTTL = 30 * 24 * time.Hour
	// RefreshRetryWindow is how long a spent refresh token may be presented
	// again without counting as theft, so a refresh whose answer was lost
	// (page reload, dropped connection) can be retried. See Refresh.
	RefreshRetryWindow = 30 * time.Second
	refreshPrefix      = "fcr_"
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

// Login checks email and password and starts a new session (a new refresh
// token family). Every failure is ErrInvalidCredentials and costs one
// argon2id verification, whether or not the email exists.
func Login(ctx context.Context, p db.Pool, s *Signer, email, password string) (Tokens, error) {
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
		t, err = issue(ctx, tx, s, userID, ver, session{})
		return err
	})
	return t, err
}

// session identifies a refresh token family and when it ends. The zero
// value means "start a new one".
type session struct {
	family  string
	expires time.Time
}

// issue creates a refresh token in the session (a new session if zero) and
// an access token for the user that carries the session ID.
func issue(ctx context.Context, tx pgx.Tx, s *Signer, userID string, ver int, in session) (Tokens, error) {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return Tokens{}, err
	}
	refresh := refreshPrefix + base64.RawURLEncoding.EncodeToString(raw)
	t := Tokens{RefreshToken: refresh, UserID: userID}
	var expires *time.Time
	if in.family != "" {
		expires = &in.expires
	}
	err := tx.QueryRow(ctx, `
		INSERT INTO refresh_tokens (user_id, family_id, token_hash, expires_at)
		VALUES ($1, coalesce(nullif($2, '')::uuid, gen_random_uuid()), $3, coalesce($4, now() + $5::interval))
		RETURNING family_id, expires_at`,
		userID, in.family, HashToken(refresh), expires, fmt.Sprintf("%d seconds", int(RefreshTokenTTL.Seconds())),
	).Scan(&t.FamilyID, &t.RefreshExpiresAt)
	if err != nil {
		return Tokens{}, fmt.Errorf("insert refresh token: %w", err)
	}
	t.AccessToken, t.AccessExpiresAt, err = s.Issue(userID, ver, t.FamilyID)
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
	return issue(ctx, tx, s, userID, ver, session{})
}

// Refresh exchanges a refresh token for a new access token and a new
// refresh token in the same session (rotation). The session's expiry does
// not move.
//
// A spent token presented again was copied, and every session of the user
// is ended (RevokeAll: all refresh tokens revoked, auth_version bumped).
// ErrRefreshTokenReused. Only revoking the session would leave whoever used
// the stolen token first with a valid access token.
//
// One exception keeps a lost answer from logging the user out everywhere:
// within RefreshRetryWindow of its use, a spent token may be presented again
// (the client reloaded, or the connection dropped, before it stored the new
// token). The session's current token is then marked spent and a new one
// issued. Theft is still detected: if whoever holds the token marked spent
// presents it, that is a reuse. ADR 0007 has the trade-off.
func Refresh(ctx context.Context, p db.Pool, s *Signer, refresh string) (Tokens, error) {
	if !strings.HasPrefix(refresh, refreshPrefix) || len(refresh) > 100 {
		return Tokens{}, ErrInvalidRefreshToken
	}
	var t Tokens
	var outcome error
	err := db.WithTx(ctx, p, func(tx pgx.Tx) error {
		// Lock the user row first, as RevokeAll and Logout do. Without it, a
		// sign-out that runs at the same moment misses the token inserted
		// here, and the session survives it.
		var userID string
		err := tx.QueryRow(ctx, `
			SELECT u.id FROM refresh_tokens t JOIN users u ON u.id = t.user_id
			WHERE t.token_hash = $1 FOR UPDATE OF u`, HashToken(refresh)).Scan(&userID)
		if errors.Is(err, pgx.ErrNoRows) {
			outcome = ErrInvalidRefreshToken
			return nil
		}
		if err != nil {
			return fmt.Errorf("lock user: %w", err)
		}
		var in session
		var used, revoked, expired, retry bool
		err = tx.QueryRow(ctx, `
			SELECT family_id, expires_at, used_at IS NOT NULL, revoked_at IS NOT NULL, expires_at <= now(),
			       coalesce(used_at > now() - $2::interval AND replaced_at IS NULL, false)
			FROM refresh_tokens WHERE token_hash = $1`,
			HashToken(refresh), fmt.Sprintf("%d milliseconds", RefreshRetryWindow.Milliseconds()),
		).Scan(&in.family, &in.expires, &used, &revoked, &expired, &retry)
		if err != nil {
			return fmt.Errorf("read refresh token: %w", err)
		}
		t.UserID, t.FamilyID = userID, in.family
		switch {
		case revoked:
			outcome = ErrInvalidRefreshToken
			return nil
		case used && !retry: // even after expiry: a late reuse is still theft
			if err := RevokeAll(ctx, tx, userID); err != nil {
				return err
			}
			// The user is emailed (ADR 0017): they may not be the one who
			// noticed, and a thief holding the password could sign in again.
			if err := outbox.Write(ctx, tx, outbox.SessionsEnded, userID, outbox.SecurityEvent{
				UserID: userID, At: time.Now().UTC()}); err != nil {
				return err
			}
			outcome = ErrRefreshTokenReused
			return nil // commit the revocation
		case expired:
			outcome = ErrInvalidRefreshToken
			return nil
		}
		// Spend the presented token. On a retry, also spend the session's
		// current token, which the lost answer carried, and mark it replaced
		// so that presenting it later counts as a reuse.
		if _, err := tx.Exec(ctx, `
			UPDATE refresh_tokens SET used_at = now(),
			       replaced_at = CASE WHEN token_hash <> $2 THEN now() END
			WHERE family_id = $1 AND used_at IS NULL AND revoked_at IS NULL`, in.family, HashToken(refresh)); err != nil {
			return fmt.Errorf("spend refresh token: %w", err)
		}
		var ver int
		if err := tx.QueryRow(ctx, `SELECT auth_version FROM users WHERE id = $1`, userID).Scan(&ver); err != nil {
			return fmt.Errorf("load user: %w", err)
		}
		t, err = issue(ctx, tx, s, userID, ver, in)
		return err
	})
	if err != nil {
		return Tokens{}, err
	}
	return t, outcome
}

// Logout ends the session the refresh token belongs to: its refresh tokens
// are revoked, and its access tokens stop working on their next request. It
// reports whether this call revoked anything (false for an unknown or
// already ended session, so repeating a logout writes no more audit rows),
// but callers answer the same either way so logout is not an oracle.
func Logout(ctx context.Context, p db.Pool, refresh string) (userID string, revoked bool, err error) {
	if !strings.HasPrefix(refresh, refreshPrefix) || len(refresh) > 100 {
		return "", false, nil
	}
	err = db.WithTx(ctx, p, func(tx pgx.Tx) error {
		// Lock the user row as Refresh does, so a refresh running at the same
		// moment either finishes first (and its token is revoked here) or
		// sees the session already ended.
		var family string
		err := tx.QueryRow(ctx, `
			SELECT u.id, t.family_id FROM refresh_tokens t JOIN users u ON u.id = t.user_id
			WHERE t.token_hash = $1 FOR UPDATE OF u`, HashToken(refresh)).Scan(&userID, &family)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("lock user: %w", err)
		}
		tag, err := tx.Exec(ctx, `
			UPDATE refresh_tokens SET revoked_at = now() WHERE family_id = $1 AND revoked_at IS NULL`, family)
		if err != nil {
			return fmt.Errorf("logout: %w", err)
		}
		revoked = tag.RowsAffected() > 0
		return nil
	})
	if err != nil || !revoked {
		return "", false, err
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

// LookupByAccessToken verifies a JWT access token and loads its user. The
// token is ErrUnknownToken when its "ver" no longer matches
// users.auth_version (logout-all, password change) or its session has ended
// (signed out, or past its expiry).
func LookupByAccessToken(ctx context.Context, q db.DBTX, s *Signer, token string) (Identity, error) {
	if s == nil {
		return Identity{}, ErrUnknownToken
	}
	a, err := s.Verify(token)
	if err != nil || !isUUID(a.SessionID) {
		return Identity{}, ErrUnknownToken
	}
	var id Identity
	var current int
	var live bool
	err = q.QueryRow(ctx, `
		SELECT u.id, u.name, u.email, u.role, u.auth_version,
		       EXISTS (SELECT 1 FROM refresh_tokens t
		               WHERE t.family_id = $2 AND t.user_id = u.id AND t.revoked_at IS NULL AND t.expires_at > now())
		FROM users u WHERE u.id = $1`, a.UserID, a.SessionID).
		Scan(&id.UserID, &id.Name, &id.Email, &id.Role, &current, &live)
	if errors.Is(err, pgx.ErrNoRows) {
		return Identity{}, ErrUnknownToken
	}
	if err != nil {
		return Identity{}, fmt.Errorf("lookup user: %w", err)
	}
	if current != a.Ver || !live {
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

// isUUID reports whether v is a UUID in its canonical text form.
func isUUID(v string) bool {
	if len(v) != 36 {
		return false
	}
	for i, c := range v {
		switch {
		case i == 8 || i == 13 || i == 18 || i == 23:
			if c != '-' {
				return false
			}
		case !('0' <= c && c <= '9' || 'a' <= c && c <= 'f' || 'A' <= c && c <= 'F'):
			return false
		}
	}
	return true
}
