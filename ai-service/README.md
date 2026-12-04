# FinCore AI service

A separate Python service (FastAPI) for **advisory, read-only** analytics over
FinCore's payment data ([ADR 0011](../docs/decisions/0011-ai-service-read-only.md)).

> The Go payment service is the only authority on balances and payment
> state. This service cannot debit, credit, approve, reject or refund. Its
> database role cannot write at all.

## Endpoints

| Method | Path | Auth | Returns |
|---|---|---|---|
| `GET` | `/healthz` | none | Process alive |
| `GET` | `/readyz` | none | Database reachable |
| `GET` | `/v1/analytics/failures?from=&to=&bucket=hour\|day` | FinCore access token, **ADMIN** | FAILED payments by reason and time, with zero-filled buckets |
| `GET` | `/v1/analytics/accounts/{account_id}?from=&to=` | FinCore access token, **ADMIN** | One account's history profile (default: last 30 days) |
| `GET` | `/v1/analytics/anomalies?from=&to=&limit=` | FinCore access token, **ADMIN** | Transfers ranked by anomaly score, with reasons (advisory; default 7 days, limit 50, max 500) |
| `GET` | `/v1/analytics/live` | FinCore access token, **ADMIN** | The last 200 payments flagged as they happened, read from NATS ([ADR 0018](../docs/decisions/0018-nats-jetstream.md)); `503 LIVE_SCORING_OFF` without `NATS_URL` |

`from` and `to` are ISO 8601 with a time zone; the default is the last 7 days.
The window may be at most 92 days, and hourly buckets at most 7 days. Unknown
or repeated parameters are refused. Amounts are decimal strings.

```json
{"from": "...", "to": "...", "bucket": "day", "payments": 7, "failed": 5, "failure_rate": 0.7143,
 "by_reason": [{"reason": "INSUFFICIENT_FUNDS", "count": 3, "amount": "37.50", "share_of_failures": 0.6}],
 "series": [{"start": "2026-03-01T00:00:00+00:00", "payments": 4, "failed": 3, "by_reason": {"INSUFFICIENT_FUNDS": 2}}]}
```

### Account profile

How one account behaves over `[from, to)`: the features anomaly detection
starts from. Exact integers throughout; median and p95 are real
payment amounts (`percentile_disc`).

```json
{"account": {"id": "...", "type": "USER", "status": "ACTIVE", "created_at": "..."},
 "from": "...", "to": "...",
 "sent": {"attempts": 41, "succeeded": 39, "failed": 2, "failure_rate": 0.0488,
          "failure_reasons": {"INSUFFICIENT_FUNDS": 2}, "amount": "31250.00",
          "median_amount": "700.00", "p95_amount": "2400.00", "max_amount": "3100.00", "counterparties": 9},
 "received": {"...": "same shape"},
 "net_flow": "-1250.00", "counterparties": 14, "new_counterparties": 3, "active_days": 22,
 "first_payment_at": "...", "last_payment_at": "...", "sent_by_hour_utc": [0, 0, "... 24 counts"]}
```

`attempts` include FAILED payments; `amount` is what actually moved. A
counterparty is *new* if the two accounts never paid each other
successfully before `from` (a failed attempt is not a payment). Account IDs must be canonical lowercase UUIDs.

### Anomalies (advisory)

An Isolation Forest ranks the window's transfers using features from each
sender's history *before* the payment: size against their median, a large
payment to a new payee, bursts, failed attempts and new payees in 10
minutes, unusual night payments, and recent inbound money. Each result
carries the features and plain-language reasons ("12 transfers by the
sender within 10 minutes"). It ranks for human review and changes nothing.
Measured against ground truth on four generated histories: precision
0.67–0.79 in the top *k*, and 58 of 70 injected incidents found. Plain rules
score about the same but almost never find odd-hour payments. The generator plants the
anomalies, so these numbers are a self-consistency check, not evidence of
fraud detection ([ADR 0013](../docs/decisions/0013-anomaly-detection.md)).
- **Bounded:** at most 100,000 rows per request, lookback included; a bigger
  window is refused, never truncated.
- **One at a time:** only one ranking runs at once, and a second gets
  `503 BUSY`.

### Data to experiment on

`fincorectl seed synthetic` loads months of seeded history into an empty
database, with ground-truth anomaly labels
([ADR 0012](../docs/decisions/0012-synthetic-payment-history.md)).

## Authentication

Log in on the Go API (`POST /api/v1/auth/login`) and send the access token. This service:

- verifies it with the **public** key only (`JWT_PUBLIC_KEY`), so it can check
  tokens but never mint them;
- applies the same rules as the Go API (EdDSA only, key id, issuer, audience, expiry);
- checks `auth_version`, so **logout-all in the Go API revokes the token here at once**;
- reads the role live (demoting an admin applies immediately);
- does not accept API tokens (`fct_…`).

## Data access

The login is a member of `fincore_ai` (migration `00012`), which can only
`SELECT` from three views:

| View | Columns |
|---|---|
| `ai_payments` | id, type, sender/receiver account, amount, currency, status, failure_reason, created_at |
| `ai_accounts` | id, type, status, currency, created_at |
| `ai_users` | id, role, auth_version (for token checks only) |

Nothing else is visible: no emails, names, token or password hashes,
balances, request IDs, or links from accounts to users. Sessions are
read-only, use UTC and time out after 5 s.

## Run

```sh
JWT_SIGNING_KEY=$(docker compose -f devops/docker-compose.yml run --rm -T fincorectl jwt-key generate)
JWT_PUBLIC_KEY=$(printf '%s\n' "$JWT_SIGNING_KEY" | docker compose -f devops/docker-compose.yml run --rm -T fincorectl jwt-key public)
export JWT_SIGNING_KEY JWT_PUBLIC_KEY
docker compose -f devops/docker-compose.yml --profile ai up -d --build --wait
curl http://127.0.0.1:8090/readyz          # metrics: http://127.0.0.1:9094/metrics
```

## Develop

```sh
cd ai-service
uv sync                                    # Python 3.13, locked dependencies
uv run ruff check . && uv run ruff format --check . && uv run mypy src
FINCORE_TEST_DATABASE_URL=postgres://... uv run pytest
```

Database tests create a throwaway database, migrate it with FinCore's own Go
migrator, and connect as a dedicated read-only login, as in production.
`devops/scripts/ai-check.sh` runs the containers end to end with the Go API.
