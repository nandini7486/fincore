# 0007: Password login, JWT access tokens and rotating refresh tokens

- **Status:** Accepted
- **Date:** 2026-11-29
- **Phase:** 7b

## Context

V1 authentication was one long-lived API token per user, issued by an
operator. That suits machine clients but not people: no login, no expiry, and
no way to end a session other than rotating the token by hand.

## Decision

| Piece | Choice | Why |
|---|---|---|
| Password storage | **argon2id**, OWASP minimum (19 MiB, t=2, p=1), PHC string | Each guess costs memory, so GPU cracking is slow |
| Hashing capacity | At most 4 hashes at once; waiters respect their request context | Memory is bounded however many logins arrive |
| Tampered hashes | Parameters bounded when parsing (m ≤ 256 MiB, t ≤ 10, p ≤ 16) | A corrupted row cannot make one login allocate gigabytes |
| Unknown emails | One dummy argon2id verification | Response time does not reveal which emails exist |
| Access token | **JWT, Ed25519**, 15 min, `iss`/`aud`/`exp`/`nbf`/`iat`/`jti`/`kid`, `sub` = user, `ver` = `auth_version` | Other services verify with the public key and cannot mint tokens |
| Algorithm | Pinned twice: `WithValidMethods(EdDSA)` and a type check in the key function | `alg: none` and "HS256 with the public key" are refused even if one layer regresses |
| Role | **Not** in the token; read from the database on every request | Demoting an admin affects tokens already issued |
| Immediate revocation | `users.auth_version`, compared on every request | Logout-all and password changes end every access token at once |
| Refresh token | Opaque `fcr_` + 256 random bits, stored as SHA-256, 30 days from sign-in (amendment), **single use**, rotated within its family | A copied token is detected the first time either party uses it |
| Reuse | A spent token presented again ends **every session of the user** (`auth.refresh_reuse` audited) | Revoking only the family would leave the thief a valid access token for 15 minutes |
| Concurrent refresh | ~~One succeeds, the other counts as reuse~~ Within 30 s, a retry (see the amendment) | A lost answer must not end every session |
| Logout | `POST /auth/logout` ends that session, its access tokens included (amendment); always `204` | It cannot be used to test token validity |
| Failures | Share the per-IP failure limit (ADR 0006) | Bounds guessing and audit growth; a correct password is never blocked by IP |
| API tokens | Unchanged and still accepted | Machine clients, load test, operators |
| Key | `JWT_SIGNING_KEY` (base64 Ed25519 seed) from `fincorectl jwt-key generate`; no default | Without it login answers `503 LOGIN_NOT_CONFIGURED`; API tokens still work |
| Passwords | Set by an operator with `fincorectl user set-password`, read from **stdin** | Keeps passwords out of shell history and `ps` |
| Cleanup | The worker deletes refresh tokens 7 days after expiry | A late reuse is still recognised within those 7 days |

## Trade-offs

- Each request costs one signature check plus the indexed user lookup API
  tokens already need.
- Logout-all also logs out every other device; that is the point.
- API tokens are not versioned: `logout-all` does not affect them. They are a
  separate, operator-managed credential.
- **Not done:** key rotation (one active key; `kid` is already in every token
  to allow it) and registration. Per-account throttling and self-service
  password change followed in [ADR 0008](0008-login-abuse-protection.md).

## Amendment (Phase 11c): sign-out ends the session for real

A review of sign-in and sign-out found four gaps, each reproduced by a test
before it was fixed:

| Gap | Fix |
|---|---|
| After **sign-out**, the session's access tokens still worked for up to 15 minutes (only logout-all bumped `auth_version`) | Access tokens carry the session ID (`sid`, the refresh token family). Every request checks that the session is live: not revoked, not expired. The AI service checks the same, through the `ai_live_sessions` view |
| **Refreshing extended a session forever** (each rotation got a fresh 30 days) | A rotated token keeps the session's expiry: a session ends 30 days after sign-in at the latest |
| **A lost refresh answer ended every session.** A page reloaded mid-refresh, or a dropped connection, presents the spent token again, which counted as theft | **Retry window:** for 30 s after its use, a spent token may be presented again. The session's current token is then spent on behalf of the lost answer and marked `replaced_at`, and a new one issued |
| **A refresh racing sign-out could survive it** (sign-out did not take the user lock) | Sign-out locks the user row first, as refresh and logout-all do |

**The retry window does not hide theft.** Whoever holds a replaced token and
presents it triggers reuse detection, which ends every session. What changes
is the timing in one case. If a thief presents a stolen token within 30 s of
the real client's refresh, the theft is now caught when one of the two next
refreshes (within 15 minutes), not at once. This is the "reuse interval" that
Auth0 and Okta also offer. Two concurrent refreshes with one token now both
succeed, and only the last token stays usable.

A spent token presented after its session expired is still a reuse: the
expiry does not hide a late theft.

Cost: the session check is an indexed `EXISTS` on `refresh_tokens(family_id)`,
inside the user lookup every request already makes. The `sid` claim is
required, so access tokens from before this change are refused once; the
client refreshes and carries on.
