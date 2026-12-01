# 0011: A separate, read-only Python AI service

- **Status:** Accepted
- **Date:** 2026-11-30
- **Phase:** 9a

## Context

The blueprint (§9) adds AI capabilities in V2: anomaly detection, failure
analysis, risk scoring and natural-language analytics. They must never put
money at risk: "AI is an extension to the payment platform, not a
dependency for moving money."

## Decision

1. **A separate service** (`ai-service/`, Python 3.13, FastAPI), with its own
   image and an opt-in Compose profile (`ai`). The payment path never calls it.
2. **The database can only be read, through three views** (migration `00012`):
   - The `fincore_ai` role has `SELECT` on `ai_payments`, `ai_accounts` and `ai_users`, and nothing else: no table grants and no writes.
   - The views run with their owner's privileges and expose only analytics columns: no emails, names, token or password hashes, request IDs, balances, or account→user links.
   - Read-only holds three times over:
     - privileges (tested with read-only switched off);
     - the login's default (`default_transaction_read_only`);
     - the service's own session settings, which also fix `TimeZone=UTC`, because `date_trunc` buckets depend on it, and a 5 s statement timeout.
3. **Tokens are verified with the public key only.** This is why 7b chose
   Ed25519. The service gets `JWT_PUBLIC_KEY` (`fincorectl jwt-key public`
   reads the seed from stdin), can verify but never mint, and applies the Go
   rules, including `auth_version`, so a logout-all in Go revokes tokens here
   at once. It does not accept API tokens.
   - Trade-off: the token's audience is `fincore-api`, shared by both
     services. A per-service audience can come with a second key or an `aud`
     list when there are more consumers.
4. **Audit:** the blueprint asks that AI output be recorded in the audit log
   *when shown to a user*. The AI role stays strictly read-only, so that
   record belongs to the component that shows it (the Go API or the Phase 11
   dashboard), not to this service.
5. **Prometheus finds it by DNS**, so it is only a scrape target when deployed.
   `FinCoreAIServiceDown` is a warning: payments are unaffected by definition.

## Tests

- **Python** (97 tests, ruff, `mypy --strict`):
  - the Go side's hostile tokens, plus subjects that are not user IDs
  - 12 writes refused, 9 base tables unreadable, the exact visible columns
  - the pool's own session settings, tested against a login whose defaults are the opposite
  - exact failure-analysis numbers on seeded data
  - immediate revocation; the role read live
  - strict parameters (11 cases), database down → 503
  - metrics labelled by route template; money as exact integers only
- **Mutation checks: 18 of 18 caught.** Two first exposed weak tests:
  - the pool test was masked by the environment (the login and server defaults already matched);
  - a line reformatted by ruff stopped one mutation from applying.
- **`ai-check.sh`:**
  - non-root, healthy, only the public key in its environment
  - the database login cannot write, even with read-only off
  - a Go-issued token is accepted, and Go's logout-all revokes it here
  - a real FAILED payment from the Go API appears in the analysis
  - database outage and recovery
  - metrics, Prometheus discovery, no secrets in logs
- **Negative controls** (the 8b lesson): the AI container was given the
  signing key and its login write privileges, and the checks failed.

## Found while building it

- PostgreSQL `sum(bigint)` returns `numeric` (a Python `Decimal`), which broke
  the integer money formatter. The SQL now casts back to `bigint`, and the
  formatter refuses anything but `int`.
- The end-to-end check's test passwords contained the email's local part, and
  7c's policy rightly refused them.
