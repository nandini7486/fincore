package httpapi

import (
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nandini7486/fincore/backend/internal/audit"
	"github.com/nandini7486/fincore/backend/internal/auth"
	"github.com/nandini7486/fincore/backend/internal/platform/db"
	"github.com/nandini7486/fincore/backend/internal/platform/httpx"
	"github.com/nandini7486/fincore/backend/internal/platform/metrics"
	"github.com/nandini7486/fincore/backend/internal/ratelimit"
)

const maxAuthBodyBytes = 1 << 10

type loginRequest struct {
	Email    string `json:"email"`
	Password string `json:"password"`
}

type refreshRequest struct {
	RefreshToken string `json:"refresh_token"`
}

type tokenResponse struct {
	AccessToken      string `json:"access_token"`
	TokenType        string `json:"token_type"`
	ExpiresIn        int    `json:"expires_in"`
	RefreshToken     string `json:"refresh_token"`
	RefreshExpiresIn int    `json:"refresh_expires_in"`
}

type authDeps struct {
	db       Pool
	signer   *auth.Signer
	failures *ratelimit.Limiter
	account  *ratelimit.Limiter
	metrics  *metrics.HTTP
}

// accountKey is the per-account limiter key: the normalized email, whether
// or not such a user exists, so throttling does not reveal which do.
func accountKey(email string) string {
	return "login:" + strings.ToLower(strings.TrimSpace(email))
}

// reserveAttempt takes one password attempt for the account before the
// (slow) check runs. Parallel guesses each hold one, so the limit is exact.
// While the account is throttled EVERY attempt is refused, the correct
// password included: otherwise guessing could continue and a success would
// still show. The caller refunds the attempt when the password is right.
func (a authDeps) reserveAttempt(w http.ResponseWriter, r *http.Request, key string) bool {
	ok, wait := a.account.Allow(key)
	if ok {
		return true
	}
	a.metrics.RateLimited("login_account")
	w.Header().Set("Retry-After", strconv.Itoa(ratelimit.RetryAfterSeconds(wait)))
	httpx.WriteError(w, r, http.StatusTooManyRequests, "RATE_LIMITED",
		"Too many password attempts for this account. Retry later.")
	return false
}

func writeTokens(w http.ResponseWriter, t auth.Tokens) {
	// Tokens must never be cached by a browser or proxy.
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Pragma", "no-cache")
	now := time.Now()
	httpx.WriteJSON(w, http.StatusOK, tokenResponse{
		AccessToken:      t.AccessToken,
		TokenType:        "Bearer",
		ExpiresIn:        int(t.AccessExpiresAt.Sub(now).Round(time.Second).Seconds()),
		RefreshToken:     t.RefreshToken,
		RefreshExpiresIn: int(t.RefreshExpiresAt.Sub(now).Round(time.Second).Seconds()),
	})
}

// failure applies the per-IP failure limit (ADR 0006) to a failed login or
// refresh: within the limit it is audited and answered with status/code;
// beyond it, 429 and no audit row.
func (a authDeps) failure(w http.ResponseWriter, r *http.Request, status int, code, msg string, entry audit.Entry) {
	if ok, wait := a.failures.Allow(httpx.ClientKey(r)); !ok {
		a.metrics.RateLimited("auth_failure")
		w.Header().Set("Retry-After", strconv.Itoa(ratelimit.RetryAfterSeconds(wait)))
		httpx.WriteError(w, r, http.StatusTooManyRequests, "RATE_LIMITED", "Too many failed attempts. Retry later.")
		return
	}
	entry.Outcome = audit.Failure
	entry.IPAddress = httpx.ClientIP(r)
	audit.WriteBestEffort(r.Context(), a.db, entry)
	httpx.WriteError(w, r, status, code, msg)
}

func (a authDeps) enabled(w http.ResponseWriter, r *http.Request) bool {
	if a.signer == nil {
		httpx.WriteError(w, r, http.StatusServiceUnavailable, "LOGIN_NOT_CONFIGURED",
			"Password login is not configured on this server. Use an API token.")
		return false
	}
	return true
}

// POST /api/v1/auth/login
func (a authDeps) login(w http.ResponseWriter, r *http.Request) {
	if !a.enabled(w, r) {
		return
	}
	var req loginRequest
	if err := decodeJSONBody(w, r, &req, maxAuthBodyBytes); err != nil {
		httpx.WriteError(w, r, http.StatusBadRequest, "INVALID_REQUEST", "Body must be {\"email\": ..., \"password\": ...}.")
		return
	}
	if req.Email == "" || req.Password == "" {
		httpx.WriteError(w, r, http.StatusBadRequest, "INVALID_REQUEST", "email and password are required.")
		return
	}
	key := accountKey(req.Email)
	if !a.reserveAttempt(w, r, key) {
		return
	}
	t, err := auth.Login(r.Context(), a.db, a.signer, req.Email, req.Password)
	if !errors.Is(err, auth.ErrInvalidCredentials) {
		a.account.Refund(key) // success, or a server error: not a guess
	}
	if errors.Is(err, auth.ErrInvalidCredentials) {
		entry := audit.Entry{Action: "auth.login", Details: map[string]any{"reason": "invalid_credentials"}}
		if t.UserID != "" {
			uid := t.UserID
			entry.ActorUserID = &uid
		}
		a.failure(w, r, http.StatusUnauthorized, "INVALID_CREDENTIALS", "Email or password is incorrect.", entry)
		return
	}
	if err != nil {
		httpx.WriteInternalError(w, r, err)
		return
	}
	uid := t.UserID
	audit.WriteBestEffort(r.Context(), a.db, audit.Entry{
		ActorUserID: &uid, Action: "auth.login", Outcome: audit.Success, IPAddress: httpx.ClientIP(r),
		ResourceType: "session", ResourceID: t.FamilyID,
	})
	writeTokens(w, t)
}

// POST /api/v1/auth/refresh
func (a authDeps) refresh(w http.ResponseWriter, r *http.Request) {
	if !a.enabled(w, r) {
		return
	}
	var req refreshRequest
	if err := decodeJSONBody(w, r, &req, maxAuthBodyBytes); err != nil || req.RefreshToken == "" {
		httpx.WriteError(w, r, http.StatusBadRequest, "INVALID_REQUEST", "Body must be {\"refresh_token\": ...}.")
		return
	}
	t, err := auth.Refresh(r.Context(), a.db, a.signer, req.RefreshToken)
	switch {
	case errors.Is(err, auth.ErrRefreshTokenReused):
		uid := t.UserID
		// Always audited: a reuse is a likely token theft. The family is
		// already revoked.
		audit.WriteBestEffort(r.Context(), a.db, audit.Entry{
			ActorUserID: &uid, Action: "auth.refresh_reuse", Outcome: audit.Denied, IPAddress: httpx.ClientIP(r),
			ResourceType: "session", ResourceID: t.FamilyID,
		})
		httpx.WriteError(w, r, http.StatusUnauthorized, "REFRESH_TOKEN_REUSED",
			"This refresh token was already used. The session has been ended; log in again.")
	case errors.Is(err, auth.ErrInvalidRefreshToken):
		a.failure(w, r, http.StatusUnauthorized, "INVALID_REFRESH_TOKEN", "Refresh token is invalid or expired; log in again.",
			audit.Entry{Action: "auth.refresh", Details: map[string]any{"reason": "invalid_refresh_token"}})
	case err != nil:
		httpx.WriteInternalError(w, r, err)
	default:
		writeTokens(w, t)
	}
}

// POST /api/v1/auth/logout: ends the session the refresh token belongs to.
// Always 204, so it cannot be used to test whether a token is valid.
func (a authDeps) logout(w http.ResponseWriter, r *http.Request) {
	var req refreshRequest
	if err := decodeJSONBody(w, r, &req, maxAuthBodyBytes); err != nil || req.RefreshToken == "" {
		httpx.WriteError(w, r, http.StatusBadRequest, "INVALID_REQUEST", "Body must be {\"refresh_token\": ...}.")
		return
	}
	userID, revoked, err := auth.Logout(r.Context(), a.db, req.RefreshToken)
	if err != nil {
		httpx.WriteInternalError(w, r, err)
		return
	}
	if revoked {
		audit.WriteBestEffort(r.Context(), a.db, audit.Entry{
			ActorUserID: &userID, Action: "auth.logout", Outcome: audit.Success, IPAddress: httpx.ClientIP(r),
		})
	}
	w.WriteHeader(http.StatusNoContent)
}

// POST /api/v1/auth/logout-all (authenticated): ends every session of the
// caller; outstanding access tokens stop working immediately.
func (a authDeps) logoutAll(w http.ResponseWriter, r *http.Request) {
	id, _ := auth.FromContext(r.Context())
	err := db.WithTx(r.Context(), a.db, func(tx pgx.Tx) error {
		if err := auth.RevokeAll(r.Context(), tx, id.UserID); err != nil {
			return err
		}
		uid := id.UserID
		return audit.Write(r.Context(), tx, audit.Entry{
			ActorUserID: &uid, Action: "auth.logout_all", Outcome: audit.Success, IPAddress: httpx.ClientIP(r),
		})
	})
	if err != nil {
		httpx.WriteInternalError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

var errPasswordChangedConcurrently = errors.New("password changed concurrently")

type passwordChangeRequest struct {
	CurrentPassword string `json:"current_password"`
	NewPassword     string `json:"new_password"`
}

// POST /api/v1/me/password (authenticated). Changes the caller's password,
// ends every other session, and returns a fresh session for this device.
// A wrong current password counts against the account's attempt limit, so a
// stolen access token cannot be used to brute-force the password.
func (a authDeps) changePassword(w http.ResponseWriter, r *http.Request) {
	id, _ := auth.FromContext(r.Context())
	var req passwordChangeRequest
	if err := decodeJSONBody(w, r, &req, 2*maxAuthBodyBytes); err != nil || req.CurrentPassword == "" || req.NewPassword == "" {
		httpx.WriteError(w, r, http.StatusBadRequest, "INVALID_REQUEST", "Body must be {\"current_password\": ..., \"new_password\": ...}.")
		return
	}
	key := accountKey(id.Email)
	if !a.reserveAttempt(w, r, key) {
		return
	}
	uid := id.UserID
	var hash *string
	if err := a.db.QueryRow(r.Context(), `SELECT password_hash FROM users WHERE id = $1`, id.UserID).Scan(&hash); err != nil {
		a.account.Refund(key)
		httpx.WriteInternalError(w, r, err)
		return
	}
	if hash == nil {
		a.account.Refund(key)
		httpx.WriteError(w, r, http.StatusConflict, "PASSWORD_NOT_SET",
			"This account has no password. An operator must set the first one.")
		return
	}
	ok, err := auth.VerifyPassword(r.Context(), req.CurrentPassword, *hash)
	if err != nil {
		a.account.Refund(key)
		httpx.WriteInternalError(w, r, err)
		return
	}
	if !ok {
		audit.WriteBestEffort(r.Context(), a.db, audit.Entry{
			ActorUserID: &uid, Action: "user.password_change", Outcome: audit.Failure, IPAddress: httpx.ClientIP(r),
			Details: map[string]any{"reason": "wrong_current_password"},
		})
		httpx.WriteError(w, r, http.StatusForbidden, "INVALID_CURRENT_PASSWORD", "The current password is incorrect.")
		return
	}
	a.account.Refund(key)
	if auth.NormalizePassword(req.NewPassword) == auth.NormalizePassword(req.CurrentPassword) {
		httpx.WriteError(w, r, http.StatusBadRequest, "PASSWORD_UNCHANGED", "The new password must differ from the current one.")
		return
	}

	var t auth.Tokens
	err = db.WithTx(r.Context(), a.db, func(tx pgx.Tx) error {
		// The current password was verified outside the transaction (it is
		// slow). Lock the row and make sure it is still the hash that was
		// verified: two concurrent changes must not both win.
		var locked *string
		if err := tx.QueryRow(r.Context(), `SELECT password_hash FROM users WHERE id = $1 FOR UPDATE`, id.UserID).Scan(&locked); err != nil {
			return err
		}
		if locked == nil || *locked != *hash {
			return errPasswordChangedConcurrently
		}
		if err := auth.SetPassword(r.Context(), tx, id.UserID, req.NewPassword); err != nil {
			return err
		}
		if err := audit.Write(r.Context(), tx, audit.Entry{
			ActorUserID: &uid, Action: "user.password_change", Outcome: audit.Success, IPAddress: httpx.ClientIP(r),
			ResourceType: "user", ResourceID: uid,
		}); err != nil {
			return err
		}
		if a.signer == nil {
			return nil
		}
		var err error
		t, err = auth.StartSession(r.Context(), tx, a.signer, id.UserID)
		return err
	})
	if errors.Is(err, errPasswordChangedConcurrently) {
		httpx.WriteError(w, r, http.StatusConflict, "PASSWORD_CHANGED_CONCURRENTLY",
			"The password was changed by another request. Log in again with the new password.")
		return
	}
	if errors.Is(err, auth.ErrWeakPassword) {
		httpx.WriteError(w, r, http.StatusBadRequest, "WEAK_PASSWORD", strings.TrimPrefix(err.Error(), auth.ErrWeakPassword.Error()+": "))
		return
	}
	if err != nil {
		httpx.WriteInternalError(w, r, err)
		return
	}
	if a.signer == nil {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	writeTokens(w, t)
}
