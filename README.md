# FinCore

[![CI](https://github.com/nandini7486/fincore/actions/workflows/ci.yml/badge.svg)](https://github.com/nandini7486/fincore/actions/workflows/ci.yml)

A learning-focused payment-processing platform: atomic account-to-account
transfers, a double-entry ledger, idempotent retries, concurrency-safe
balance updates, and an append-only audit log — built in Go on PostgreSQL.

> FinCore is a **simulation and portfolio project**. It does not move real
> money or connect to real banking rails.

## Documentation

| Document | What it covers |
|---|---|
| [Project blueprint](docs/FINCORE_PROJECT_BLUEPRINT.md) | Requirements, architecture, API, roadmap, confirmed decisions |
| [Database schema design](docs/database/schema-design.md) | ER diagram, constraints, invariants, roles, migration plan |
| [Decision records](docs/decisions/) | Why key design choices were made |
| [Testing](docs/TESTING.md) | Test layers, failure scenarios, status-code coverage, mutation checks |

## Status

| Phase | Focus | State |
|---|---|---|
| 0 | Repo, Go module, Compose, CI | ✅ Done |
| 1 | PostgreSQL schema and migrations | ✅ Done |
| 2 | Go API: auth, accounts, top-ups, payments, ledger, audit log | ✅ Done |
| 3 | Idempotency and concurrency | ✅ Done |
| 4 | Failure injection and test hardening | ✅ Done |
| 5 | Outbox, background worker, in-app notifications | ✅ Done |
| 6 | Docker image, metrics, load test, V1 release | ✅ Done — **V1.0.0** |
| 7 | Rate limiting, password login + JWT, login abuse protection | ✅ Done (7a, 7b, 7c) — **v1.1.0** |
| 8 | Prometheus + Grafana dashboards and alerts | ✅ Done (8a, 8b) |
| 9 | Python fundamentals and FastAPI | ✅ Done (9a read-only AI service, 9b synthetic history + account profiles) |
| 10 | Data analysis and anomaly detection | ✅ Isolation Forest ranking with reasons, scored against ground truth ([ADR 0013](docs/decisions/0013-anomaly-detection.md)) |

Phase 2 is delivered in four PRs:

| Step | Contents | State |
|---|---|---|
| 2a | API foundation: config, DB pool, router, request IDs, errors, logging, `/readyz`, token auth, audit writer, `fincorectl` | ✅ Done |
| 2b | Accounts: create and get | ✅ Done |
| 2c | Money parsing, top-ups, payments, ledger | ✅ Done |
| 2d | Payment details and account history (cursor pagination) | ✅ Done |

V2 (Phases 7–12): hardened auth, dashboards, Python AI service, React UI with
live notifications (SSE), webhooks. See the blueprint §12.

## Performance (measured)

On one laptop running the load generator, API, worker and PostgreSQL together
(i7-1185G7, default PostgreSQL config, 10 connections):

- **p99 2.7–3.5 ms** for a mixed workload at 50–440 req/s; healthy (p99 < 20 ms) up to ≈ 1,300 req/s; saturates at ≈ 1,900 req/s.
- Worst-case contention (every transfer on one of 2 accounts): ≈ 410 transfers/s per account, **no deadlocks or errors**.
- **0 unexpected responses in 739,578 requests**; duplicates charged once; books reconcile after every run.

Method, limits found (CPU, then pool size, then row locks), one unexplained
stall and how to reproduce: [docs/performance](docs/performance/README.md).

## Problems this project tackles

These are well-known, expensive problems in real payment systems. Large
fintechs solve them with dedicated teams and years of hardening. FinCore
applies the same proven techniques at small scale, and **tests each one**,
so every design choice can be explained and demonstrated.

| Problem in real payment systems | What goes wrong | FinCore's approach | Status |
|---|---|---|---|
| **Duplicate charges on retries** | A mobile client times out and retries; the server processes the payment twice | Required `Idempotency-Key`; the key is claimed with `INSERT … ON CONFLICT DO NOTHING` **inside** the payment transaction, and retries replay the stored response ([blueprint §6.3](docs/FINCORE_PROJECT_BLUEPRINT.md#63-why-the-claim-is-inside-the-transaction)) | ✅ in-transaction claim, replay, `409`; double-charge race tested ([ADR 0003](docs/decisions/0003-idempotency-claim-inside-the-transaction.md)) |
| **Double-spend under concurrency** | Two simultaneous payments both pass the balance check and overdraw the account | Both account rows locked in one statement, in ID order, and funds checked while locked; a database `CHECK` makes negative user balances impossible even if code is wrong | ✅ locking, `CHECK`, concurrency test |
| **Deadlocks between opposite transfers** | A→B and B→A lock rows in opposite orders and block each other | Deterministic lock order (`ORDER BY id FOR UPDATE`), plus `lock_timeout` returned as a retryable `503` | ✅ tested; more scenarios Phase 3 |
| **Ledger drift** | Stored balances slowly disagree with transaction history, and nobody can say which is right | Balance is only a projection; the **append-only double-entry ledger** is the source of truth; a reconciliation check verifies every balance and that the global ledger sums to zero | ✅ ledger · `fincorectl reconcile` (one snapshot, exit 1 on any problem), run after every payment test |
| **Lost or phantom events (dual writes)** | The payment commits but the notification event is lost, or the event is sent for a payment that rolled back | **Transactional outbox**: the event row commits in the same transaction as the money; a worker delivers it afterwards | ✅ event written in the payment transaction; `cmd/worker` delivers with `SKIP LOCKED`, retries, idempotent consumer ([ADR 0004](docs/decisions/0004-transactional-outbox-and-worker.md)) |
| **Money moves without an audit trail** | Ops and compliance cannot answer "who did what, when, from where" | Audit record written **in the same transaction** as each change, so it cannot be missing; every record carries the request ID, which also appears in logs and errors | ✅ users, auth, accounts, payments, top-ups |
| **Floating-point money bugs** | `0.1 + 0.2 ≠ 0.3`; rounding errors accumulate in balances | Money is `BIGINT` paise in the database and `int64` in Go; the API uses decimal strings like `"2000.00"`, never JSON numbers | ✅ |
| **Broken object-level authorization (IDOR)** | Changing an ID in the URL exposes another customer's account (OWASP API Top 10 #1) | Identity comes only from the token; any account you may not see returns the **same 404**, and probing is audited ([ADR 0001](docs/decisions/0001-not-found-for-inaccessible-accounts.md)) | ✅ |
| **Over-privileged application database user** | A bug or injection can rewrite history | The API runs as `fincore_app`, which has no `UPDATE`/`DELETE` on the ledger or audit log; a trigger blocks them anyway; tests run with exactly these privileges | ✅ |

## AI in FinCore (V2, planned)

AI is planned for V2 as a separate Python service. It is **advisory**: it
helps people find problems faster, but it never moves money.

### Why add AI to a payment system

Rule-based checks ("block payments over ₹X", "flag more than N payments per
hour") are predictable, but they have two well-known weaknesses in fintech:

- **False positives:** static rules block legitimate customers, who then
  contact support or leave.
- **Unknown patterns:** rules only catch the patterns someone thought of in
  advance.

Machine learning helps with both, but only if its output is **explainable**
(risk teams and regulators must know *why* something was flagged) and if it
learns from **clean, trustworthy data**. Messy, mutable data is one of the main
reasons fintech ML projects fail.

### What the AI service will do

| Capability | What it does | Who it helps |
|---|---|---|
| **Anomaly detection** | Scores each payment against the account's own history (amount, velocity, new counterparty, time of day) using an unsupervised model such as Isolation Forest | Risk team: reviews unusual payments first |
| **Explainable risk scores** | Every flag lists the features that drove it, e.g. "amount 12× this account's median" | Reviewers and auditors: no black-box decisions |
| **Failure analysis** | Groups `FAILED` payments by reason, time window and account features to spot systemic issues early | Ops: finds incidents before support tickets do |
| **Natural-language analytics** | Turns a plain-English question into one of a fixed set of **pre-approved** queries, never free-form SQL | Non-engineers: answers without database access |

### How the V1 backend makes this possible

The V1 design is what makes the AI trustworthy:

- **Immutable history.** The ledger and audit log are append-only, so models
  train on data that cannot be silently edited.
- **Failures are kept.** Business-rule failures are stored as `FAILED`
  payments with a `failure_reason`, not discarded, so there is labeled data
  for failure analysis.
- **Correlated records.** One request ID links logs, audit records and
  payments, so every flag can be traced to the exact request.
- **Events without coupling.** The outbox lets the AI service consume
  payment events without slowing down or risking the payment path.

### Safety boundary

- The Go payment service is the only authority on balances and payment state.
- AI cannot debit, credit, approve, reject or refund. Its database role is
  **read-only**.
- AI output is advisory, explained, and recorded in the audit log when shown
  to a user.
- Experiments use synthetic or anonymized data.

See [blueprint §9](docs/FINCORE_PROJECT_BLUEPRINT.md#9-ai-intelligence-service-----v2).

## What exists today

**API**

| Method | Path | Auth | Purpose |
|---|---|---|---|
| `GET` | `/healthz` | — | Process is alive |
| `GET` | `/readyz` | — | Database is reachable |
| `POST` | `/api/v1/auth/login` | — (email + password) | Returns a 15-min access token and a 30-day refresh token |
| `POST` | `/api/v1/auth/refresh` | — (refresh token) | Rotates: new access + refresh token; the old one is spent |
| `POST` | `/api/v1/auth/logout` | — (refresh token) | Ends that session (always `204`) |
| `POST` | `/api/v1/auth/logout-all` | Bearer token | Ends every session; outstanding access tokens stop at once |
| `POST` | `/api/v1/me/password` | Bearer token | Change your password; ends other sessions, returns a fresh one |
| `GET` | `/api/v1/me` | Bearer token | Returns the authenticated user and `auth_method` |
| `POST` | `/api/v1/accounts` | Bearer token | Open an INR account (balance `0.00`, `ACTIVE`) |
| `GET` | `/api/v1/accounts/{account_id}` | Bearer token, owner only | Account details and balance |
| `POST` | `/api/v1/accounts/{account_id}/topups` | Bearer token, **admin** | Fund an account from the treasury |
| `POST` | `/api/v1/payments` | Bearer token, sender owner | Transfer between accounts |
| `GET` | `/api/v1/payments/{payment_id}` | Bearer token, sender or receiver owner | Payment details (incl. `failure_reason`) |
| `GET` | `/api/v1/accounts/{account_id}/payments?limit=&cursor=` | Bearer token, owner only | Payment history, newest first |
| `GET` | `/api/v1/notifications?limit=&cursor=` | Bearer token | Your notifications, newest first (delivered by the worker) |

- Every response carries an `X-Request-ID` (client-supplied if well-formed,
  otherwise generated). The same ID appears in logs, error bodies and audit records.
- Errors use one envelope: `{"error": {"code", "message", "request_id"}}`.
- Request bodies are strict: exactly one JSON object, exact lower-case keys,
  no duplicate keys, nothing after the object; repeated `limit`/`cursor` are
  refused. One body has one meaning, whoever parses it
  ([ADR 0005](docs/decisions/0005-strict-json-request-bodies.md)).
- **Rate limits** ([ADR 0006](docs/decisions/0006-rate-limiting.md)), all
  returning `429 RATE_LIMITED` with `Retry-After`:
  - failed authentications per IP: 10/min, burst 20. Beyond that, failures are
    refused **without** an audit row; valid tokens are never blocked;
  - per user: 50 req/s, burst 100;
  - payments and top-ups per user: 10/s, burst 20. A refused payment keeps
    its `Idempotency-Key`, so a later retry charges once.
- If the database is unreachable, every route returns `503
  DATABASE_UNAVAILABLE` with `Retry-After` within milliseconds (nothing was
  sent to the database, so retrying is safe); `/healthz` stays `200`.
- One structured JSON log line per request; headers and bodies are never logged.
- Panics become a logged `500` without leaking details.
- Graceful shutdown lets in-flight requests finish.
- Money is returned as a decimal string (`"0.00"`), never a JSON number.
- Accounts you may not see (someone else's, the treasury, missing or malformed
  IDs) all return the same `404 ACCOUNT_NOT_FOUND`.

**Payments and top-ups**

- Amounts are decimal strings (`"2000.00"`): greater than zero, at most two
  decimal places, up to ₹1,00,00,000.00. No floats, signs or exponents.
- One transaction per payment: lock both accounts **in ID order**, check the
  rules while locked, then write the payment, both balance changes, one DEBIT
  and one CREDIT ledger entry, and the audit record.
- Business-rule failures (`INSUFFICIENT_FUNDS`, `ACCOUNT_INACTIVE`,
  `CURRENCY_MISMATCH`) are stored as `FAILED` payments and return `422` with
  the `payment_id`; no money moves.
- Lock or statement timeouts return `503 SERVICE_BUSY` with `Retry-After`;
  nothing is committed, so retrying is safe.
- Top-ups move money from the treasury, the only account allowed to go
  negative. Its balance equals the money issued.
- **`Idempotency-Key` is required.** Send a new UUID per payment and the same
  one on every retry. A retry of a completed request returns the stored
  response with `Idempotent-Replayed: true` and moves no money; the same key
  with a different request is `409 IDEMPOTENCY_KEY_REUSED`. Keys are per user
  and expire after 24 hours. See [ADR 0003](docs/decisions/0003-idempotency-claim-inside-the-transaction.md).

**History**

- Sent and received payments, including `FAILED` ones, newest first.
- **Keyset pagination** on `(created_at, id)`: follow `next_cursor` until it is
  `null`. Pages stay correct while new payments arrive, and a deep page costs
  the same as the first (two index scans, ~0.3 ms on 200k payments). See
  [ADR 0002](docs/decisions/0002-keyset-pagination-for-history.md).
- `limit` 1-100 (default 20); invalid `limit` or `cursor` returns `400`.

**Password login (Phase 7b, [ADR 0007](docs/decisions/0007-password-login-and-jwt.md))**

- Passwords are argon2id hashes (12–256 bytes), set by an operator:
  `fincorectl user set-password -email E` reads the password from stdin.
- `POST /api/v1/auth/login` returns a **15-minute JWT access token** (Ed25519)
  and a **30-day refresh token**. Every failure is the same `401
  INVALID_CREDENTIALS`, and takes the same time.
- Refresh tokens are **single use**. Presenting a spent one means it was
  copied: **every session of the user ends**, including issued access tokens.
- `logout-all` and password changes revoke access tokens **immediately**
  (`users.auth_version`), not when they expire. Roles are read live.
- **Login abuse** ([ADR 0008](docs/decisions/0008-login-abuse-protection.md)):
  at most 10 password attempts per account, then 1/min, **from any IP**
  (stops password spraying). While throttled even the right password gets
  `429`; unknown emails are throttled identically. `POST /api/v1/me/password`
  changes your password (wrong current passwords count too).
- Policy (NIST 800-63B): Unicode NFKC-normalized, 12–256 bytes, not common,
  not a repeated pattern or sequence, not containing your email or name.
- Needs `JWT_SIGNING_KEY` (`fincorectl jwt-key generate`); without it, login
  returns `503 LOGIN_NOT_CONFIGURED` and API tokens still work.

**Authentication (V1)**

- Users are created by an operator with `fincorectl`, which prints a random
  API token **once**. Only its SHA-256 hash is stored.
- Requests send `Authorization: Bearer <token>`. Missing or invalid tokens get
  `401` and an `auth.failure` audit record (the token is never recorded).
- Identity always comes from the token, never from the request body.

**Database**

- 10 migrations: `users`, `accounts`, `payments`, `ledger_entries`,
  `idempotency_records`, `audit_log`, `outbox_events`, `notifications`, plus
  the INR treasury account.
- Database-enforced safety nets: non-negative user balances, one treasury per
  currency, no self-payments, `FAILED` ⇔ failure reason, at most one debit and
  one credit per payment, unique idempotency key per user.
- Append-only ledger and audit log: a trigger rejects `UPDATE`, `DELETE` and
  `TRUNCATE`, and the `fincore_app` role is never granted those privileges.

## Reconciliation

`fincorectl reconcile` proves the books balance. In one `REPEATABLE READ`
snapshot (so payments committing meanwhile cannot cause false alarms) it
checks that:

1. every account balance equals the sum of its ledger entries,
2. the whole ledger sums to zero (money is never created or destroyed),
3. every successful payment has exactly one DEBIT on the sender and one
   CREDIT on the receiver, for the payment's amount,
4. failed payments have no ledger entries.

```text
$ fincorectl reconcile
Checked 3 accounts, 2 payments, 4 ledger entries.
Ledger sum: 0 (must be 0)
Accounts whose balance disagrees with the ledger: 1
  646782bc-… (USER): stored 59000, ledger 9000, difference 50000
Payments with wrong ledger entries: 0
PROBLEMS FOUND: investigate before moving more money.
```

Exit codes (0 OK, 1 problems, 2 error) make it usable from cron or CI. Each
run is audited as `reconciliation.run`. The payment tests run the same
reconciler after every test, and its own tests corrupt the books five
different ways (including a credit posted to the wrong account, which leaves
every total looking correct) to prove each is caught.

## Notifications

No external or paid service. A successful payment writes an event to the
PostgreSQL **outbox** in the same transaction; the worker (`cmd/worker`)
turns it into an in-app notification for the receiver, such as
"You received ₹2,000.00 from Alice." Several workers can run at once
(`FOR UPDATE SKIP LOCKED`); failed events retry with backoff; redelivery
never duplicates a notification. See [ADR 0004](docs/decisions/0004-transactional-outbox-and-worker.md).
Read them with `GET /api/v1/notifications?limit=&cursor=` (newest first, the
same keyset pagination as payment history, each with its `payment_id`). V2 adds Server-Sent Events,
webhooks and optional Mailpit email on top of the same worker.
See [blueprint §8.6](docs/FINCORE_PROJECT_BLUEPRINT.md#86-notifications).

## Prerequisites

- Go (see `backend/go.mod` for the minimum version)
- Docker Desktop (WSL2 backend on Windows)

## Run with Docker (everything)

```sh
docker compose -f devops/docker-compose.yml up -d --build --wait   # postgres -> migrate -> api + worker
docker compose -f devops/docker-compose.yml run --rm fincorectl user create -name Alice -email alice@example.com
curl http://localhost:8080/readyz
curl http://localhost:9090/metrics        # API metrics (internal port; worker: 9091)
```

The API and worker connect as a least-privilege login that cannot modify
ledger or audit rows.

For analytics and experiments, load months of seeded, back-dated history
into an **empty** database ([ADR 0012](docs/decisions/0012-synthetic-payment-history.md)).
It reconciles before it commits, and `-labels` writes the injected
anomalies' ground truth:

```sh
docker compose -f devops/docker-compose.yml run --rm fincorectl seed synthetic -seed 42 -users 200 -days 120 -end 2026-11-30
``` See [devops/README.md](devops/README.md) for the image,
the start order, privileges and the metrics list.

## Monitoring (Prometheus, Alertmanager, Grafana)

```sh
docker compose -f devops/docker-compose.yml --profile monitoring up -d --build --wait
```

Grafana at http://127.0.0.1:3000 (dashboards **FinCore overview** and
**FinCore SLOs**), 17 tested alerts including **"the books do not balance"**
(the worker reconciles every 5 minutes) and SLO burn-rate alerts
(availability 99.9%, latency 99% < 100 ms), and a runbook for each. See
[devops/monitoring](devops/monitoring/README.md) and
[ADR 0009](docs/decisions/0009-monitoring-and-alerting.md).

## AI service (Python, read-only)

A separate FastAPI service for advisory analytics. It **cannot write to the
database** and verifies FinCore access tokens with the **public key only**.
First feature: failure analysis (FAILED payments by reason over time, admins
only). See [ai-service/README.md](ai-service/README.md) and
[ADR 0011](docs/decisions/0011-ai-service-read-only.md).

## Run locally (Go on the host)

```sh
cp devops/.env.example devops/.env                          # adjust values if needed
docker compose -f devops/docker-compose.yml up -d postgres  # start PostgreSQL

cd backend
export DATABASE_URL=postgres://fincore:fincore_local_dev@localhost:5432/fincore?sslmode=disable
go run ./cmd/migrate up              # apply migrations

# create a user and get an API token (shown once)
go run ./cmd/fincorectl user create -name "Alice" -email alice@example.com

go run ./cmd/api                     # API on http://localhost:8080
go run ./cmd/worker                  # in another terminal: notifications + cleanup
curl http://localhost:8080/readyz
curl -H "Authorization: Bearer <token>" http://localhost:8080/api/v1/me
curl -X POST -H "Authorization: Bearer <token>" http://localhost:8080/api/v1/accounts
curl -H "Authorization: Bearer <token>" http://localhost:8080/api/v1/accounts/<account_id>
# admin token: fund an account
curl -X POST -H "Authorization: Bearer <admin_token>" -H 'Content-Type: application/json' \
     -H "Idempotency-Key: $(uuidgen)" \
     -d '{"amount":"5000.00","currency":"INR"}' http://localhost:8080/api/v1/accounts/<account_id>/topups
# transfer
curl -X POST -H "Authorization: Bearer <token>" -H 'Content-Type: application/json' \
     -H "Idempotency-Key: $(uuidgen)" \
     -d '{"sender_account_id":"<from>","receiver_account_id":"<to>","amount":"2000.00","currency":"INR"}' \
     http://localhost:8080/api/v1/payments
# history (then add &cursor=<next_cursor> for the next page)
curl -H "Authorization: Bearer <token>" "http://localhost:8080/api/v1/accounts/<account_id>/payments?limit=20"
```

PowerShell: use `$env:DATABASE_URL = "postgres://..."` instead of `export`.

| Variable | Default | Purpose |
|---|---|---|
| `DATABASE_URL` | — (required) | PostgreSQL connection string |
| `HTTP_ADDR` | `:8080` | Listen address |
| `METRICS_ADDR` | API `:9090`, worker `:9091` | Internal `/metrics` listener; `off` disables |
| `JWT_SIGNING_KEY` | — (login disabled) | Base64 Ed25519 seed for access tokens; `fincorectl jwt-key generate` |
| `RATE_LIMIT_AUTH_FAILURES_PER_MIN` / `_BURST` | `10` / `20` | Failed authentications per client IP |
| `RATE_LIMIT_USER_PER_SEC` / `_BURST` | `50` / `100` | Authenticated requests per user |
| `RATE_LIMIT_MONEY_PER_SEC` / `_BURST` | `10` / `20` | Payments + top-ups per user |
| `RATE_LIMIT_LOGIN_PER_ACCOUNT_PER_MIN` / `_BURST` | `1` / `10` | Password attempts per account, from any IP |
| `RATE_LIMIT_MAX_KEYS` | `100000` | Buckets kept per limiter (memory bound); `0` rate or burst disables a limit |
| `DB_MAX_CONNS` | `10` | Connection pool size |
| `RECONCILE_INTERVAL` | `5m` | Worker: how often to reconcile the books and export `fincore_reconcile_*`; `off` disables |
| `WORKER_POLL_INTERVAL` | `1s` | Worker: how often to look for outbox events |
| `IDEMPOTENCY_CLEANUP_INTERVAL` | `1m` | Worker: how often to delete expired idempotency keys |

Commands:

| Command | Purpose |
|---|---|
| `go run ./cmd/api` | Run the API server |
| `go run ./cmd/worker` | Run the outbox worker (notifications, key cleanup) |
| `go run ./cmd/migrate up\|down\|reset\|status` | Manage migrations |
| `go run ./cmd/fincorectl user create -name N -email E [-role ADMIN]` | Create a user and print its token |
| `go run ./cmd/fincorectl user set-password -email E` | Set a password (read from stdin); ends the user's sessions |
| `go run ./cmd/fincorectl jwt-key generate` | Print a new `JWT_SIGNING_KEY` |
| `go run ./cmd/fincorectl jwt-key public` | Print the public key for a signing key read from stdin (for the AI service) |
| `go run ./cmd/fincorectl reconcile [-json]` | Check the books balance; exit 0 OK, 1 problems found, 2 error |

## Test

```sh
cd backend
go vet ./...
go test ./...                        # unit tests; database tests are skipped
```

Database tests create (and drop) their **own throwaway database per test
package**, and run the code under test as the restricted `fincore_app` role —
the same privileges the API has. Point them at a server where the user may
create databases:

```sh
export FINCORE_TEST_DATABASE_URL=postgres://fincore:fincore_local_dev@localhost:5432/fincore?sslmode=disable
go test ./...
```

End-to-end gate (builds the real binaries, fresh database, every endpoint
over HTTP, then reconciliation):

```sh
FINCORE_ADMIN_DATABASE_URL=$FINCORE_TEST_DATABASE_URL devops/scripts/smoke.sh
```

Deployment gate (builds the Docker image and checks the whole Compose stack:
release-step migrations, least-privilege login, metrics, graceful stop):

```sh
devops/scripts/compose-check.sh
```

Everything above in one command, the gate before every phase:

```sh
FINCORE_TEST_DATABASE_URL=... devops/scripts/gate.sh
```

Load test (k6 against the Compose stack; see [docs/performance](docs/performance/README.md)):

```sh
devops/scripts/loadtest.sh steady    # or: ramp, hot
```

CI runs everything, including the database tests, a migrate CLI round trip,
`fincorectl reconcile`, the smoke test and the Compose check, on every push
and pull request.
See [docs/TESTING.md](docs/TESTING.md) for failure scenarios and coverage.

## Repository layout

The repo has three areas — **backend**, **frontend**, **devops** — plus
shared docs. `.github/` stays at the root because GitHub only reads
workflows from there.

| Folder | Contents | State |
|---|---|---|
| [`backend/`](backend) | Go API, CLIs, migrations, tests | Active |
| [`frontend/`](frontend) | React + TypeScript dashboard | Planned (V2) |
| [`devops/`](devops) | Dockerfile, Compose stack, env template, gate scripts | Active |
| [`docs/`](docs) | Blueprint, schema design, decisions | Active |
| [`.github/`](.github) | CI workflow | Active |

```text
backend/
  cmd/api/              HTTP API server
  cmd/worker/           Outbox worker (notifications, idempotency cleanup)
  cmd/migrate/          Migration runner (up, down, reset, status)
  cmd/fincorectl/       Operator CLI (create users, reconcile)
  internal/
    accounts/           Account creation and owner-only reads
    audit/              Append-only audit log writer
    auth/               Bearer-token auth, identity, role checks
    httpapi/            Router, middleware, handlers
    idempotency/        Idempotency-Key claim, fingerprint, stored responses
    money/              Minor units <-> decimal strings (no floats), ₹ display
    notifications/      Outbox consumer: in-app notifications
    outbox/             Transactional outbox: Write + worker (SKIP LOCKED, retries)
    payments/           Transfers, top-ups, ledger entries, history (keyset pagination)
    reconcile/          Books check: balances vs ledger, zero sum, per-payment entries
    users/              User creation
    platform/           config, db (pool, WithTx), cursor, httpx (JSON/errors), ids, metrics, reqctx
    testutil/testdb/    Per-package throwaway test databases
  migrations/           goose SQL migrations (embedded) + schema tests
frontend/               React + TypeScript dashboard (V2, placeholder)
devops/
  docker-compose.yml    Full stack: postgres, migrate, api, worker, fincorectl
  .env.example          Template for devops/.env (git-ignored)
  docker/               Dockerfile (distroless, non-root), postgres first-boot script
  scripts/              gate.sh, smoke.sh, compose-check.sh, loadtest.{sh,js} + report
docs/
  database/             Schema design
  performance/          V1 baseline report and raw results
  decisions/            Architecture decision records (ADRs)
.github/workflows/      CI
```

## Changelog

- **Phase 9a — read-only AI service:** `ai-service/` (Python 3.13, FastAPI,
  uv): failure analysis; tokens verified with the public key only, with
  immediate revocation across services; migration 12 gives `fincore_ai` SELECT
  on three minimal views and nothing else; image, `ai` Compose profile,
  Prometheus DNS discovery, `FinCoreAIServiceDown`; 97 Python tests,
  `ai-check.sh` (26 checks) in CI and the gate
  ([ADR 0011](docs/decisions/0011-ai-service-read-only.md)).

- **Phase 8b — SLOs:** availability (99.9% not 5xx) and latency (99% within
  100 ms) SLOs generated from one definition, with multi-window multi-burn-rate
  alerts (page and ticket, every burn pair tested in isolation), an SLO
  dashboard, and `loadtest.sh MONITORING=1`, which checks Prometheus against k6
  (exact request count, p99, no false alarms). Fixed: **4 checks that could not
  fail** (`! … | grep -q` under `pipefail`), including compose-check's
  "no token in logs" since 6a; Grafana **downloaded plugins from the internet** at
  startup despite "nothing leaves the machine"; the gate now names a missing
  test database instead of failing 100+ tests
  ([ADR 0010](docs/decisions/0010-slos-and-burn-rate-alerts.md)). Phase 8 complete.

- **Phase 8a — monitoring and alerts:** Prometheus v3.16.0, Alertmanager
  v0.35.1 and Grafana 13.3.2 under a `monitoring` Compose profile; the worker
  reconciles every 5 min and exports the result; 13 alerts with promtool unit
  tests (generated, coverage- and runbook-checked) and inhibition; a generated
  23-panel dashboard; `RUNBOOK.md`; `monitoring-lint.sh` and
  `monitoring-check.sh` (real alerts driven end to end) in CI and the gate.
  Load-test results no longer overwrite earlier runs
  ([ADR 0009](docs/decisions/0009-monitoring-and-alerting.md)).

- **Phase 7c — login abuse protection:** per-account throttling (reserve and
  refund, exact under concurrency, no success signal while throttled, no
  existence oracle); `POST /api/v1/me/password` with a concurrent-change
  guard; NIST-style policy with NFKC normalization, blocklist, patterns and
  user context. Fixed: NUL in the login email returned `500`, and **NUL in a
  request let it escape the audit log** (since Phase 2). Smoke 56 checks,
  compose-check 50 ([ADR 0008](docs/decisions/0008-login-abuse-protection.md)).
  Phase 7 complete.

- **Phase 7b — password login + JWT:** migration 11 (`password_hash`,
  `auth_version`, `refresh_tokens`); argon2id with bounded concurrency and
  tamper-proof parsing; Ed25519 JWT access tokens (algorithm pinned twice);
  rotating single-use refresh tokens where reuse ends every session;
  immediate revocation through `auth_version`; login/refresh/logout/logout-all;
  `fincorectl user set-password` (stdin) and `jwt-key generate`; worker cleans
  up old refresh tokens. Smoke 50 checks, compose-check 48
  ([ADR 0007](docs/decisions/0007-password-login-and-jwt.md)).

- **Phase 7a — rate limiting:** bounded in-memory token buckets for auth
  failures per IP (refused unaudited beyond the limit, closing the V1
  audit-log limitation), requests per user and money writes per user; `429` +
  `Retry-After`; `fincore_rate_limited_total`; `RATE_LIMIT_*` settings;
  `compose-check.sh` 44 checks ([ADR 0006](docs/decisions/0006-rate-limiting.md)).

- **Adversarial hardening (before V1.0.0):** 160+ new hostile-input and
  failure tests. Fixed: JSON request smuggling (a duplicate `"amount"` key
  charged ₹900 instead of ₹1; case-variant keys and trailing `}`/`]` were
  accepted); concurrent `migrate up` raced and failed (now holds a PostgreSQL
  advisory lock); an unreachable database returned `500` (now `503
  DATABASE_UNAVAILABLE` + `Retry-After`); repeated query parameters were
  silently resolved. `compose-check.sh` now stops and restarts PostgreSQL
  under the running stack (40 checks). Documented limitation: unauthenticated
  requests each write one audit row until rate limiting (Phase 7).

- **V1.0.0 / Phase 6b — load test and release:** k6 load test
  (`devops/scripts/loadtest.{sh,js}`: steady, ramp, hot-account profiles)
  against the Compose stack, sampling pool, lock, wait-event and outbox
  metrics; the [performance baseline](docs/performance/README.md) with raw
  results; a p99 regression guard derived from it; `devops/scripts/gate.sh`
  (the phase gate, now in the repo). Fixed: the Docker build failed when
  Compose was run from `backend/` (Dockerfile outside the build context); the
  context is now the repo root. **V1 complete.**

- **Phase 6a — Docker image and metrics:** multi-stage Dockerfile (one
  distroless, non-root image with all four binaries; about 70 MB); full Compose
  stack with migrations as a release step and a least-privilege database
  login for the API and worker; Prometheus `/metrics` on an internal port
  (HTTP by route pattern, pool stats, outbox backlog and lag, build info);
  `devops/scripts/compose-check.sh` (30 checks) in CI. `scripts/` moved to
  `devops/scripts/` to match the blueprint layout.

- **Phase 5b — notifications API:** `GET /api/v1/notifications` (caller's own,
  newest first, keyset pagination, `payment_id`); shared `platform/cursor`
  and `pageParams`; migration 10 adds `(user_id, created_at DESC, id DESC)`
  (0.25 ms per page on 200k notifications); the smoke test now runs the
  worker and checks notifications over HTTP (35 checks). Phase 5 complete.
- **Phase 5a — outbox and worker:** successful payments write
  `payment.succeeded` / `topup.succeeded` in the same transaction;
  `cmd/worker` delivers them (`SKIP LOCKED`, savepoint per handler, retries
  with backoff, panic-safe) to an idempotent notifications consumer, and
  deletes expired idempotency keys in batches; `money.FormatINR`
  ([ADR 0004](docs/decisions/0004-transactional-outbox-and-worker.md)).
- **Phase 4b — process failures:** tests that build and run the real API
  binary: `kill -9` mid-payment (rolled back; after restart the same key
  charges once) and `SIGTERM` mid-payment (new connections refused, the
  in-flight payment commits, exit 0). Phase 4 complete.
- **Phase 4a — failure injection:** tests that break audit and ledger writes,
  kill the database connection and disconnect the client mid-payment, each
  proving nothing partial survives and the retry charges once; client
  disconnects logged as `499` warnings instead of `500` errors; migration 9
  refuses rollback once money has moved; `devops/scripts/smoke.sh` end-to-end gate
  in CI; `docs/TESTING.md`.
- **Phase 3b — reconciliation and stress:** `internal/reconcile` and
  `fincorectl reconcile [-json]` (snapshot isolation, audited, exit codes);
  payment tests now use the real reconciler; five corruption scenarios
  tested; HTTP stress test with random concurrent payments, concurrent
  top-ups and double-sent requests ends with balanced books and balances
  matching an independent model. Phase 3 complete.
- **Phase 3a — idempotency:** required `Idempotency-Key` on payments and
  top-ups; claim inside the payment transaction, replay of `201`/`422`,
  `409` on reuse, per-user scope, 24-hour expiry; `idempotency.conflict`
  audited ([ADR 0003](docs/decisions/0003-idempotency-claim-inside-the-transaction.md)).
  A deterministic in-flight duplicate test catches a naive check-then-insert
  10/10 times.
- **Phase 2d — reading payments:** `GET /api/v1/payments/{id}` (sender or
  receiver owner) and `GET /api/v1/accounts/{id}/payments` with keyset
  pagination and an opaque cursor ([ADR 0002](docs/decisions/0002-keyset-pagination-for-history.md));
  `failure_reason` in payment responses; shared `ids.IsUUID`,
  `ownedAccount` and `auditDenied` helpers. Tests cover gaps, duplicates,
  timestamp ties and payments arriving mid-scroll. Phase 2 complete.
- **Phase 2c — money movement:** strict `money.Parse` (fuzz-tested round trip),
  `POST /api/v1/payments` and admin `POST /api/v1/accounts/{id}/topups`;
  ordered row locks, rules checked under lock, double-entry ledger, `FAILED`
  payments for rule failures (`422`), `lock_timeout`/`statement_timeout` as
  `503`, validation failures audited. Tests check ledger invariants after
  every scenario, concurrency (no overdraft, no deadlock) and lock timeouts.
- **Phase 2b — accounts:** `POST /api/v1/accounts` and owner-only
  `GET /api/v1/accounts/{account_id}`; `account.create` audited in the same
  transaction; uniform `404` plus `authz.denied` audit for other users'
  accounts ([ADR 0001](docs/decisions/0001-not-found-for-inaccessible-accounts.md));
  `money.Format` for decimal-string balances. README: problems FinCore
  tackles and the V2 AI plan.
- **Repo layout:** split into `backend/`, `frontend/` and `devops/`;
  `docker-compose.yml` and `.env.example` moved to `devops/`; CI and docs updated.
- **Phase 2a — API foundation:** config, pgx pool and `WithTx`, chi router,
  request IDs, JSON error envelope, access logging, panic recovery, `/readyz`,
  bearer-token auth with audited failures, `RequireRole`, audit writer,
  `fincorectl user create`, `GET /api/v1/me`. Tests use per-package
  throwaway databases and the `fincore_app` role.
- **Spec — notifications:** outbox → worker → in-app notifications in V1;
  SSE, webhooks, optional Mailpit email in V2 (blueprint §8.6, decision #11).
- **Phase 1 — migrations:** 9 goose migrations, `cmd/migrate` CLI, schema
  tests for constraints, append-only triggers and role grants; CI now runs
  against a PostgreSQL service.
- **Phase 1 — schema design:** ER diagram and constraints agreed
  ([PR #1](https://github.com/nandini7486/fincore/pull/1)); account history
  served from two `payments` indexes.
- **Phase 0:** repository, Go module, `/healthz`, Docker Compose PostgreSQL, CI.
