# 0011: A separate, read-only Python AI service

- **Status:** Accepted
- **Date:** 2026-11-30
- **Phase:** 9a

## Context

The original plan ([blueprint](../archive/FINCORE_PROJECT_BLUEPRINT.md) §9)
adds AI capabilities in V2: anomaly detection, failure analysis, risk scoring
and natural-language analytics. They must never put money at risk: "AI is an
extension to the payment platform, not a dependency for moving money."

## Decision

1. **A separate service** (`ai-service/`, Python 3.13, FastAPI), with its own
   image and an opt-in Compose profile (`ai`). The payment path never calls it.
2. **The database can only be read, through three views** (migration `00012`).
   The `fincore_ai` role has `SELECT` on `ai_payments`, `ai_accounts` and
   `ai_users` and nothing else. The views expose only analytics columns: no
   emails, names, token or password hashes, request IDs, balances, or
   account→user links. Read-only holds three times over: privileges, the
   login's `default_transaction_read_only`, and the service's own session
   settings (which also fix `TimeZone=UTC`, because `date_trunc` buckets depend
   on it, and a 5 s statement timeout).
3. **Tokens are verified with the public key only** (why
   [ADR 0007](0007-password-login-and-jwt.md) chose Ed25519). The service gets
   `JWT_PUBLIC_KEY`, can verify but never mint, and applies the Go rules
   including `auth_version` and the live-session check (`sid`, through the
   `ai_live_sessions` view, which shows no token hashes), so a sign-out or
   logout-all in Go revokes tokens here at once.
   It does not accept API tokens.
4. **Audit:** AI output must be audited *when shown to a user*. The AI role
   stays strictly read-only, so that record belongs to the component that
   shows it (the Go API or the Phase 11 dashboard).
5. **Prometheus finds it by DNS**, so it is only a scrape target when deployed.
   `FinCoreAIServiceDown` is a warning: payments are unaffected by definition.

## Trade-offs

- Two languages and two images to maintain, in exchange for the Python ML
  ecosystem and a hard boundary around money.
- The token audience is `fincore-api`, shared by both services. A per-service
  audience can come with a second key or an `aud` list when there are more
  consumers.
- PostgreSQL `sum(bigint)` returns `numeric`; the SQL casts back to `bigint`
  and the money formatter refuses anything but `int`, so money stays exact.
