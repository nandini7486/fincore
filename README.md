# FinCore

[![CI](https://github.com/nandini7486/fincore/actions/workflows/ci.yml/badge.svg)](https://github.com/nandini7486/fincore/actions/workflows/ci.yml)

A payment-processing backend built to learn and show how real payment systems
stay correct. It has:
- atomic account-to-account transfers on a double-entry ledger
- idempotent retries and concurrency-safe balances
- an append-only audit log and a transactional outbox

It is written in Go on PostgreSQL, with a read-only Python service for analytics.

> FinCore is a **simulation and portfolio project**. It does not move real
> money or connect to real banking rails.

## Documentation

| Document | What it covers |
|---|---|
| [Decision records](docs/decisions/) | Why each design choice was made |
| [Testing](docs/TESTING.md) | How to run, the gate, failure scenarios, findings, mutation checks |
| [Security assessment](docs/security/vapt-2026-12.md) | VAPT of the running stack: scope, findings and fixes, deployment requirements |
| [Performance](docs/performance/README.md) | Load-test method and results |
| [Changelog](docs/CHANGELOG.md) | What each phase delivered and fixed |
| [Archive](docs/archive/) | The original plan and Phase 1 schema design (historical) |
| [devops](devops/README.md), [monitoring](devops/monitoring/README.md), [AI service](ai-service/README.md) | Running and operating each part, backups |

## Status

| Phase | Focus | State |
|---|---|---|
| 0–5 | Schema, API, payments, idempotency, failure tests, outbox and worker | ✅ |
| 6 | Docker image, metrics, load test | ✅ **v1.0.0** |
| 7 | Rate limiting, password login and JWT, login abuse protection | ✅ **v1.1.0** |
| 8 | Prometheus, Grafana, alerts, SLOs | ✅ |
| 9 | Read-only Python AI service; synthetic history; account profiles | ✅ |
| 10 | Anomaly detection (Isolation Forest, reasons in words) | ✅ |
| 11 | Live notifications (SSE); React dashboard ([ADR 0015](docs/decisions/0015-dashboard.md)) | ✅ |
| 12 | Webhooks: signed, retried for 24 h, SSRF-safe; delivery log, resend, secret rotation, alerts and a dashboard panel ([ADR 0016](docs/decisions/0016-webhooks.md)) | ✅ |
| 13a | Email receipts and security emails over SMTP, to Mailpit locally; injection-safe ([ADR 0017](docs/decisions/0017-email.md)) | ✅ |
| 13b | Payment events on NATS JetStream; the AI service scores each payment as it happens ([ADR 0018](docs/decisions/0018-nats-jetstream.md)) | ✅ |
| 13c | Free hosted deployment: one Oracle Always Free Arm VM, Caddy with Let's Encrypt, required secrets, nightly backups ([ADR 0019](docs/decisions/0019-free-deployment.md), [how to deploy](docs/DEPLOY.md)) | ✅ (tested locally; the server is yours to create) |

## Problems this project tackles

| Problem in real payment systems | FinCore's approach |
|---|---|
| **Duplicate charges on retries** | Required `Idempotency-Key`, claimed **inside** the payment transaction; a retry replays the stored response ([ADR 0003](docs/decisions/0003-idempotency-claim-inside-the-transaction.md)) |
| **Double spend under concurrency** | Both account rows are locked in one statement, in ID order, and funds are checked while locked; a `CHECK` forbids negative user balances |
| **Deadlocks between opposite transfers** | Deterministic lock order, plus `lock_timeout` returned as a retryable `503` |
| **Ledger drift** | Balances are a projection of an **append-only double-entry ledger**; `fincorectl reconcile` proves they agree and the ledger sums to zero |
| **Lost or phantom events** | **Transactional outbox**: the event commits with the money, and a worker delivers it ([ADR 0004](docs/decisions/0004-transactional-outbox-and-worker.md)) |
| **Money moves without an audit trail** | An audit record in the same transaction as every change, linked to logs by request ID |
| **Floating-point money** | `BIGINT` paise in the database, `int64` in Go, decimal strings (`"2000.00"`) in the API |
| **IDOR** | Identity comes only from the token; any account you may not see is the same `404` ([ADR 0001](docs/decisions/0001-not-found-for-inaccessible-accounts.md)) |
| **Over-privileged database login** | The app may update only the columns it needs. It has no `UPDATE`/`DELETE` on payments, ledger or audit log, and a trigger also blocks them |

## API

| Method | Path | Auth | Purpose |
|---|---|---|---|
| `GET` | `/healthz`, `/readyz` | — | Process alive; database reachable |
| `POST` | `/api/v1/auth/login` | email + password | 15-minute access token and refresh token; the session lasts at most 30 days |
| `POST` | `/api/v1/auth/refresh` | refresh token | Rotates both tokens; the old refresh token is spent |
| `POST` | `/api/v1/auth/logout` | refresh token | Ends that session and its access tokens at once (always `204`) |
| `POST` | `/api/v1/auth/logout-all` | Bearer | Ends every session at once |
| `POST` | `/api/v1/me/password` | Bearer | Change password; ends other sessions |
| `GET` | `/api/v1/me` | Bearer | The authenticated user |
| `GET` | `/api/v1/accounts` | Bearer | Your accounts |
| `POST` | `/api/v1/accounts` | Bearer | Open an INR account |
| `GET` | `/api/v1/accounts/{account_id}` | Bearer, owner | Account and balance |
| `POST` | `/api/v1/accounts/{account_id}/topups` | Bearer, **admin** | Fund an account from the treasury |
| `POST` | `/api/v1/payments` | Bearer, sender's owner | Transfer between accounts |
| `GET` | `/api/v1/payments/{payment_id}` | Bearer, sender's or receiver's owner | Payment details |
| `GET` | `/api/v1/accounts/{account_id}/payments?limit=&cursor=` | Bearer, owner | History, newest first |
| `GET` | `/api/v1/notifications?limit=&cursor=` | Bearer | Your notifications, newest first |
| `GET` | `/api/v1/notifications/stream` | Bearer | New notifications live, as Server-Sent Events ([ADR 0014](docs/decisions/0014-live-notifications-over-sse.md)) |
| `POST` | `/api/v1/webhooks` | Bearer | Register a URL to be told when money moves; the signing secret is returned **once** ([ADR 0016](docs/decisions/0016-webhooks.md)) |
| `GET` | `/api/v1/webhooks` | Bearer | Your webhooks (no secrets) |
| `DELETE` | `/api/v1/webhooks/{webhook_id}` | Bearer, owner | Remove a webhook; its pending deliveries stop |
| `GET` | `/api/v1/webhooks/{webhook_id}/deliveries?limit=&cursor=` | Bearer, owner | Delivery log, newest first: status, attempts, last HTTP status and error, next attempt |
| `POST` | `/api/v1/webhooks/{webhook_id}/deliveries/{delivery_id}/retry` | Bearer, owner | Resend a `failed` delivery (same `id` and body, a fresh 24 h window); `409` if it has not failed or the webhook was removed |
| `POST` | `/api/v1/webhooks/{webhook_id}/rotate-secret` | Bearer, owner | New signing secret, returned **once**; the old one keeps signing for 24 h |
| `GET` | `/api/v1/me/preferences` | Bearer | Your settings: `{"email_receipts": true}` |
| `PUT` | `/api/v1/me/preferences` | Bearer | Turn payment receipts by email on or off. Security emails are always sent ([ADR 0017](docs/decisions/0017-email.md)) |

**Receiving webhooks.** Each request carries `FinCore-Signature:
t=<unix seconds>,v1=<hex>`. To check it, compute HMAC-SHA256 with your
secret over `<t>.<raw body>`, compare in constant time, and reject a `t`
more than 5 minutes old. Answer `2xx` within 10 seconds; anything else is
retried with backoff for 24 hours. Delivery is at least once:
de-duplicate on the body's `id`, which is also in `FinCore-Webhook-Id`.
URLs must be `https` and public: private, loopback and metadata addresses
are refused when registering and again when connecting.
After a secret rotation the header carries two signatures for 24 hours,
`t=..,v1=<new>,v1=<old>`: accept the message if any `v1` matches.

**Rules worth knowing:**
- **Amounts** are decimal strings, greater than 0 with at most two decimals,
  up to ₹1,00,00,000.00. The limit is enforced in the API, in `payments` and
  by the database.
- **Every payment is one transaction:**
  1. lock both accounts
  2. check the rules
  3. write the payment, both balances, one DEBIT and one CREDIT, the audit
     record and the outbox event
- **Rule failures** (`INSUFFICIENT_FUNDS`, `ACCOUNT_INACTIVE`,
  `CURRENCY_MISMATCH`) are stored as `FAILED` payments and return `422`. No
  money moves.
- **`Idempotency-Key` is required on payments and top-ups:**
  - A retry with the same key replays the response (`Idempotent-Replayed: true`).
  - The same key with a different body is `409`.
  - Keys are per user and last 24 hours.
- **Errors** use one envelope, `{"error": {"code", "message", "request_id"}}`.
  Request bodies are strict JSON ([ADR 0005](docs/decisions/0005-strict-json-request-bodies.md)).
- **Lock or statement timeouts** return `503 SERVICE_BUSY` with `Retry-After`;
  nothing is committed. An unreachable database returns `503 DATABASE_UNAVAILABLE`.
- **History and notifications** use keyset pagination
  ([ADR 0002](docs/decisions/0002-keyset-pagination-for-history.md)).
- **Login** ([ADR 0007](docs/decisions/0007-password-login-and-jwt.md),
  [ADR 0008](docs/decisions/0008-login-abuse-protection.md)):
  - Passwords are stored as argon2id hashes.
  - Access tokens are Ed25519 JWTs.
  - Refresh tokens are single use, and reusing one ends every session.
  - Logout-all and password changes revoke access tokens immediately.
  - Attempts are throttled per account, from any IP.
- **Rate limits** ([ADR 0006](docs/decisions/0006-rate-limiting.md)):
  - failed authentications per client (IPv4 address or IPv6 /64)
  - requests per user
  - payments per user
  - Limits are held in memory, per API instance.

## Reconciliation

`fincorectl reconcile` checks, in one `REPEATABLE READ` snapshot, that:
1. Every balance equals the sum of its ledger entries.
2. The ledger sums to zero.
3. Every successful payment has exactly one matching DEBIT and one matching CREDIT.
4. Failed payments have no entries.
5. Every success event matches a successful payment.

Exit codes are 0 (OK), 1 (problems found) and 2 (error). The worker runs the same check every 5 minutes and exports the result, and an alert fires if the books do not balance.

## AI service (Python, read-only, advisory)

A separate FastAPI service ([ai-service/README.md](ai-service/README.md)):
- **Access:** it can read only three minimal database views. It verifies
  FinCore tokens with the public key only.
- **What it offers** (admin only):
  - failure analysis
  - account profiles
  - an **anomaly ranking**: transfers ranked by an Isolation Forest, each with
    reasons in words such as "12 transfers within 10 minutes"
- **Data:** it is built and scored on seeded synthetic history with
  ground-truth labels (`fincorectl seed synthetic`).
- **Limits:** it never approves, blocks or reverses anything. What its
  numbers are worth is stated in [ADR 0013](docs/decisions/0013-anomaly-detection.md).

## Run with Docker

```sh
docker compose -f devops/docker-compose.yml up -d --build --wait   # postgres -> migrate -> api + worker, mailpit, nats
docker compose -f devops/docker-compose.yml run --rm fincorectl user create -name Alice -email alice@example.com
curl http://localhost:8080/readyz
```

Add:
- `--profile web` for the dashboard (http://127.0.0.1:8081; set a password with `fincorectl user set-password`)
- `--profile monitoring` for Prometheus, Alertmanager and Grafana (http://127.0.0.1:3000)
- `--profile ai` for the AI service

Every email the worker sends is in Mailpit at http://127.0.0.1:8025; none
leaves the machine. The worker also publishes each payment to NATS
JetStream, where the AI service (with `--profile ai`) scores it as it
happens: `GET /v1/analytics/live` on the AI service. See [devops/README.md](devops/README.md) for the image,
start order, privileges and metrics.

## Run locally (Go on the host)

```sh
cp devops/.env.example devops/.env
docker compose -f devops/docker-compose.yml up -d postgres
cd backend
export DATABASE_URL=postgres://fincore:fincore_local_dev@localhost:5432/fincore?sslmode=disable
go run ./cmd/migrate up
go run ./cmd/fincorectl user create -name Alice -email alice@example.com   # prints an API token once
go run ./cmd/api        # http://localhost:8080
go run ./cmd/worker     # in another terminal
```

```sh
curl -X POST -H "Authorization: Bearer <token>" http://localhost:8080/api/v1/accounts
curl -X POST -H "Authorization: Bearer <admin_token>" -H 'Content-Type: application/json' \
     -H "Idempotency-Key: $(uuidgen)" -d '{"amount":"5000.00","currency":"INR"}' \
     http://localhost:8080/api/v1/accounts/<account_id>/topups
curl -X POST -H "Authorization: Bearer <token>" -H 'Content-Type: application/json' \
     -H "Idempotency-Key: $(uuidgen)" \
     -d '{"sender_account_id":"<from>","receiver_account_id":"<to>","amount":"2000.00","currency":"INR"}' \
     http://localhost:8080/api/v1/payments
```

| Variable | Default | Purpose |
|---|---|---|
| `DATABASE_URL` | required | PostgreSQL connection string |
| `HTTP_ADDR` | `:8080` | Listen address |
| `METRICS_ADDR` | API `:9090`, worker `:9091` | Internal `/metrics`; `off` disables |
| `JWT_SIGNING_KEY` | none (login disabled) | `fincorectl jwt-key generate` |
| `RATE_LIMIT_AUTH_FAILURES_PER_MIN` / `_BURST` | `10` / `20` | Failed authentications per client |
| `RATE_LIMIT_USER_PER_SEC` / `_BURST` | `50` / `100` | Requests per user |
| `RATE_LIMIT_MONEY_PER_SEC` / `_BURST` | `10` / `20` | Payments and top-ups per user |
| `RATE_LIMIT_LOGIN_PER_ACCOUNT_PER_MIN` / `_BURST` | `1` / `10` | Password attempts per account |
| `RATE_LIMIT_LOGIN_PER_IP_PER_MIN` / `_BURST` | `30` / `30` | Password attempts per client IP, checked before hashing |
| `RATE_LIMIT_MAX_KEYS` | `100000` | Buckets per limiter; a `0` rate or burst disables a limit |
| `DB_MAX_CONNS` | `10` | Pool size |
| `RECONCILE_INTERVAL` | `5m` | Worker reconciliation; `off` disables |
| `WORKER_POLL_INTERVAL` | `1s` | Outbox polling |
| `IDEMPOTENCY_CLEANUP_INTERVAL` | `1m` | Expired key cleanup |
| `TRUSTED_PROXIES` | none | CIDRs of reverse proxies whose `X-Real-IP` is believed (Compose: the dashboard's nginx) |

`fincorectl` commands:
- `user create`
- `user set-password` (reads stdin)
- `jwt-key generate` and `jwt-key public`
- `reconcile [-json]`
- `seed synthetic`

## Test

```sh
export FINCORE_TEST_DATABASE_URL=postgres://fincore:fincore_local_dev@localhost:5432/fincore?sslmode=disable
cd backend && go test -race ./...              # each package gets its own throwaway database
FINCORE_TEST_DATABASE_URL=... devops/scripts/gate.sh   # everything CI runs, in order
```

- **Database tests** run as the restricted `fincore_app` role. Without the
  variable they skip; in CI they fail instead (`FINCORE_REQUIRE_DB`).
- **CI** runs the Go, Python, smoke, Compose, monitoring and AI checks on every
  push. The load test (`devops/scripts/loadtest.sh`) is run by hand.
- **More:** [docs/TESTING.md](docs/TESTING.md).

## Repository layout

```text
backend/
  cmd/{api,worker,migrate,fincorectl}   binaries
  internal/
    accounts audit auth users            identity and accounts
    payments money idempotency           money movement and ledger
    outbox notifications                 events and their delivery
    reconcile                            the books check
    httpapi ratelimit                    HTTP layer
    synthetic                            seeded history for analytics
    platform/                            config, db, cursor, httpx, ids, metrics, reqctx
    testutil/testdb/                     throwaway test databases
  migrations/                            goose SQL migrations and schema tests
ai-service/                              Python FastAPI analytics (src layout, uv)
frontend/                                React + TypeScript dashboard (Vite), nginx image, Playwright tests
devops/
  docker-compose.yml  docker/            image and Compose stack
  monitoring/                            Prometheus, Alertmanager, Grafana, runbook
  scripts/                               gate, smoke, compose/AI/monitoring checks, load test
docs/                                    decisions, testing, performance, changelog, archive
```
