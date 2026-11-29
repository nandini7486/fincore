# 0008: Login abuse protection and self-service password change

- **Status:** Accepted
- **Date:** 2026-11-29
- **Phase:** 7c

## Context

7b added password login. The per-IP failure limit (ADR 0006) stops one
address from guessing, but not **password spraying**: many addresses (a
botnet, or rotating proxies) each trying a few passwords against one account.
Users also had no way to change their own password.

## Decision

### Per-account throttling

A limiter keyed by the **normalized email** (`lower(trim(email))`): burst 10,
then 1 attempt per minute, from **any** IP (`RATE_LIMIT_LOGIN_PER_ACCOUNT_*`).

1. **Reserve, then refund.** An attempt takes a token *before* the password
   check and gives it back if the password is right. Parallel guesses each
   hold a token while argon2id runs, so exactly `burst` get through however
   many arrive at once (tested with 30 in parallel).
2. **While throttled, every attempt is refused, including the correct
   password.** If the correct password still worked, guessing could continue
   and a hit would still show.
3. **Unknown emails are throttled exactly like real ones**, so throttling does
   not reveal which accounts exist.
4. **Wrong current passwords on `POST /me/password` use the same bucket**, so
   a stolen access token cannot be used to brute-force the password.

**Trade-off:** anyone who knows an email can keep that account's *password*
login throttled, at one wrong guess a minute. API tokens and existing sessions
are unaffected. CAPTCHA, email unlock links or a second factor would remove
this, but each needs infrastructure FinCore does not have yet. This is the
standard trade-off: a slow, bounded nuisance versus unlimited guessing.

### Self-service password change

`POST /api/v1/me/password {current_password, new_password}`, authenticated.

- It **ends every other session** and returns a **fresh session** for this
  device.
- The new password must pass the policy and differ from the current one after
  normalization.
- **Concurrent changes:** the current password is verified outside the
  transaction (it is slow). Inside, the row is locked (`FOR UPDATE`) and must
  still hold the hash that was verified, otherwise `409`. Two devices changing
  the password at the same moment cannot both win (tested).
- An account without a password gets `409 PASSWORD_NOT_SET`; an operator sets
  the first one.

### Password policy (NIST SP 800-63B)

- **Unicode NFKC normalization** when setting *and* verifying, so `é` typed
  as one code point or as `e` + accent, or in full-width form, is the same
  password. Length is checked *after* normalization.
- 12 to 256 bytes. **No composition rules** ("one digit, one symbol"): NIST
  advises against them.
- **Rejected:** a small blocklist of common passwords that pass the length rule
  (compared case- and space-insensitively), one repeated unit
  (`abcabcabcabc`), simple sequences (`234567890123`, `zyxwvutsrqpon`), and
  passwords containing the user's email, its local part or their name.
- The `WEAK_PASSWORD` message says which rule failed.

## Found by the adversarial pass

- **A NUL byte in the login email returned `500`:** PostgreSQL `text` cannot
  hold NUL. Such emails now fail like any wrong credential, with the same
  dummy-hash cost.
- **Audit evasion (present since Phase 2).** `audit_log.details` is `jsonb`,
  which also rejects NUL. A request with `%00` in its path, or NUL in a body
  field, made the audit insert fail, and best-effort writes only *log* that.
  **3 failed requests wrote 0 audit rows.** `audit.Write` now makes every
  string storable (NUL and invalid UTF-8 become `U+FFFD`) for every caller,
  so the evidence is kept and made visible.

## Tests

- **Throttling** (`httpapi/abuse_test.go`): spraying from 20 IPs, the correct
  password refused while throttled, identical throttling for unknown emails,
  successes refunded, normalized keys, 30 parallel guesses → exactly 5 × `401`.
- **Password change:** fresh session, other sessions end, policy errors say
  why, unchanged-after-normalization refused, strict body (no `user_id`),
  brute-forcing the current password throttled, concurrent changes → one winner.
- **Policy** (`auth/policy_test.go`): 20 cases; NFKC composed, decomposed and
  full-width forms; length checked after normalization.
- **Hostile inputs:** 19 hostile login and token-misuse inputs, and NUL cannot
  evade the audit log.
- **End to end:** `smoke.sh` 56 checks and `compose-check.sh` 50 cover the
  password change, and per-account throttling in the container.
