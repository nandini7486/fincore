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
| Refresh token | Opaque `fcr_` + 256 random bits, stored as SHA-256, 30 days, **single use**, rotated within its family | A copied token is detected the first time either party uses it |
| Reuse | A spent token presented again ends **every session of the user** (`auth.refresh_reuse` audited) | Revoking only the family would leave the thief a valid access token for 15 minutes |
| Concurrent refresh | One succeeds, the other counts as reuse | Strict and simple; clients must not share a refresh token between threads |
| Logout | `POST /auth/logout` ends that session; always `204` | It cannot be used to test token validity |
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
