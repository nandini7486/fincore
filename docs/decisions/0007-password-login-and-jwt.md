# 0007: Password login, JWT access tokens and rotating refresh tokens

- **Status:** Accepted
- **Date:** 2026-11-29
- **Phase:** 7b

## Context

V1 authentication was one long-lived API token per user, issued by an
operator. That suits machine clients but not people: there was no login, no
expiry, and no way to end a session other than rotating the token by hand.

## Decision

| Piece | Choice | Why |
|---|---|---|
| Password storage | **argon2id**, OWASP minimum (19 MiB, t=2, p=1), PHC string | Each guess costs memory, so GPU cracking is slow |
| Hashing capacity | At most 4 hashes at once (semaphore); waiters respect their request context | 4 × 19 MiB is bounded however many logins arrive |
| Tampered hashes | Parameters bounded when parsing (m ≤ 256 MiB, t ≤ 10, p ≤ 16) | A corrupted row cannot make one login allocate gigabytes |
| Unknown emails | One dummy argon2id verification | Response time does not reveal which emails exist (tested, best of 7) |
| Access token | **JWT, Ed25519 (EdDSA)**, 15 min, `iss`/`aud`/`exp`/`nbf`/`iat`/`jti`/`kid`, `sub` = user, `ver` = `auth_version` | The V2 AI service can verify with the public key without being able to mint tokens |
| Algorithm | Pinned twice: `WithValidMethods(EdDSA)` and a type check in the key function | `alg: none` and "HS256 signed with the public key" are both refused, even if one layer regresses |
| Role | **Not** in the token; read from the database on every request | Demoting an admin takes effect on tokens already issued |
| Immediate revocation | `users.auth_version`, compared on every request (the same primary-key lookup as API tokens) | Logout everywhere and password changes end every access token at once, not 15 minutes later |
| Refresh token | Opaque `fcr_` + 256 random bits, stored as SHA-256, 30 days, **single use**: each refresh rotates it within the same family | A copied token is detected the first time either party uses it |
| Reuse | A used token presented again → **every session of the user ends** (all refresh tokens revoked, `auth_version` bumped), audited as `auth.refresh_reuse` | Revoking only the family would leave whoever used the stolen token first with a valid access token for up to 15 minutes |
| Concurrent refresh | One token, two simultaneous refreshes: one succeeds, the other is a reuse | Strict and simple. A client must not share a refresh token between threads |
| Logout | `POST /auth/logout` ends that session; always `204`, so it cannot test token validity | |
| Failures | Login and refresh failures share the per-IP failure limit (ADR 0006): audited within it, `429` and unaudited beyond | Bounds both password guessing and audit growth. A correct password is never blocked by the IP |
| API tokens | Unchanged and still accepted | Machine clients, the load test, operators |
| Key | `JWT_SIGNING_KEY` (base64 Ed25519 seed), generated with `fincorectl jwt-key generate`. No default anywhere | Without a key, login answers `503 LOGIN_NOT_CONFIGURED` and API tokens still work |
| Passwords | Set by an operator: `fincorectl user set-password`, read from **stdin**, never from a flag | Keeps passwords out of shell history and `ps` |
| Cleanup | The worker deletes refresh tokens 7 days after they expire | Within those 7 days a late reuse is still recognised |

## Consequences

- Each request with an access token costs one signature check (microseconds)
  plus the same indexed user lookup API tokens already need.
- Logout everywhere also logs out every other device; that is the point.
- API tokens are not versioned: `logout-all` does not affect them. They are a
  separate, operator-managed credential.
- **Not done yet:** key rotation (one active key; a `kid` is already in every
  token to allow it), self-service password change and registration, and
  per-account login throttling (Phase 7c).

## Tests

- `internal/auth`:
  - **hashing:** salted, policy bounds, 13 malformed or tampered hashes each rejected in under 50 ms, concurrency capped at 4 with cancellable waiters, the dummy hash costs as much as a real one
  - **JWT:** issue and verify, leeway, issued-in-the-future
  - **22 hostile tokens:** `alg: none`, HS256 with the public key, another key, wrong or missing `kid`, swapped payload, stripped signature, wrong `iss`/`aud`, missing `exp`, `nbf` in the future, missing `sub`, `ver` 0 or a string, malformed shapes
- `internal/httpapi/session_test.go`:
  - **login:** login and use, indistinguishable failures, strict bodies
  - **refresh:** rotation, reuse ends every session, 8 concurrent refreshes give exactly one success, expired and garbage tokens rejected
  - **logout:** logout, logout-all revokes access tokens at once, password change ends sessions
  - **other:** role read live, login disabled without a key, login failures rate-limited, **login timing does not reveal emails**
- `migrations`: argon2id-only hashes, `auth_version > 0`, 32-byte unique token hashes, expiry after creation.
- `cmd/worker`: cleanup deletes only tokens past the 7-day reuse window.
- `smoke.sh` (50 checks) and `compose-check.sh` (48): the full flow with the real binaries and in the container; no token or password appears in any log.
- Mutation checks: see the PR.
