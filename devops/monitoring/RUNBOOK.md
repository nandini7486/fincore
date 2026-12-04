# FinCore alert runbook

Every alert in `prometheus/rules/fincore.yml` links here. **Critical** means
act now; **warning** means act today. Commands assume the repository root
and the Compose stack (`dc` = `docker compose -f devops/docker-compose.yml`).

First moves for any alert:

1. Open Grafana → **FinCore overview** (`http://127.0.0.1:3000`). The Health row
   shows books, reconciliation age, API, worker, and firing alerts.
2. Check the logs for the request IDs involved: `dc logs --tail 200 api worker`.
3. Alertmanager (`http://127.0.0.1:19093`) shows what is firing and what is
   inhibited (one outage pages once; follow-on alerts are suppressed).

---

## FinCoreBooksUnbalanced
**Critical.** Periodic reconciliation found the books do not balance: the
ledger does not sum to zero, an account balance differs from its ledger
entries, or a payment has the wrong entries. **Money may be wrong.**

1. Get the details: `dc run --rm fincorectl reconcile -json`. It lists the
   exact accounts and payments.
2. **Do not "fix" balances by hand.** The ledger is append-only and is the
   source of truth; a balance that disagrees with it is the suspect.
3. Find out how it happened. Check the `audit_log` around the affected
   accounts' last payments, and look for anything that wrote to `accounts`
   outside the API, such as a manual SQL session or a migration.
4. Corrections go through a reviewed, audited process (an adjusting payment),
   never a silent `UPDATE`.
5. The alert resolves on the next reconciliation that finds the books balanced.

## FinCoreReconcileStale
**Warning.** Reconciliation has not completed for 15 minutes, so nobody is
checking the books.

- The worker is up but the reconciliation fails: look for `reconciliation failed to run`
  in `dc logs worker`. It is usually the database (see FinCoreDatabaseUnavailable).
- `RECONCILE_INTERVAL=off` disables it on purpose. Re-enable it.

## FinCoreAPIDown
**Critical.** Prometheus cannot scrape the API for 1 minute, or the target
is missing entirely.

- `dc ps api`, then `dc logs --tail 100 api`. Startup fails if `DATABASE_URL`,
  `JWT_SIGNING_KEY` or a rate-limit setting is invalid; the log says which.
- After a crash, `restart: unless-stopped` restarts it. A restart loop shows a growing `RestartCount`.
- The 5xx, latency and pool alerts for the API are inhibited while this fires.

## FinCoreWorkerDown
**Critical.** The worker is not running: notifications are not delivered
and the books are not being reconciled. Payments still work, and events
queue safely in the outbox.

- `dc ps worker`, `dc logs --tail 100 worker`, then `dc up -d worker`.
- When it is back, the queued events drain (about 1,000 per second, see
  `docs/performance`). Outbox and reconciliation alerts are inhibited meanwhile.

## FinCoreAIServiceDown
**Warning.** The AI service (`--profile ai`, ADR 0011) has been unreachable
for 5 minutes. Advisory analytics are unavailable, and nothing else is
affected: it is read-only and never on the payment path.

- `dc --profile ai ps ai`, `dc --profile ai logs --tail 100 ai`. It refuses to
  start if `DATABASE_URL` or `JWT_PUBLIC_KEY` is missing or invalid (exit 2).
- If it runs but `/readyz` fails, check the `fincore_ai_login` database role
  (created on the volume's first start by `docker/postgres-init`).

## FinCoreDatabaseUnavailable
**Critical.** `/readyz` fails: the API cannot reach PostgreSQL. Every
database route returns `503 DATABASE_UNAVAILABLE` with `Retry-After`, and
nothing is half-written.

- `dc ps postgres`, `dc logs --tail 100 postgres`. Check disk space and the
  connection limit (`SELECT count(*) FROM pg_stat_activity`).
- The API and worker reconnect by themselves when the database returns
  (tested by `compose-check.sh`); no restart is needed.

## FinCoreHigh5xxRate
**Critical.** More than 1% of API requests fail with 5xx for 5 minutes,
with enough traffic to judge (> 0.1 req/s).

- In Grafana, check **Responses by status** and **Payments by outcome** to see which status codes and routes.
- `503 SERVICE_BUSY` means lock contention, usually on one hot account
  (see `docs/performance`, hot-account profile): look at `lock_waiters` and the
  slow-request logs.
- `503 DATABASE_UNAVAILABLE` means the database: see above.
- `500 INTERNAL` means a bug. The logs have the request ID and the error. Every
  failure is rolled back, so retries with the same `Idempotency-Key` are safe.

## FinCoreHighLatency
**Warning.** API p99 has been above 250 ms for 10 minutes. The baseline is
about 3 ms, and the measured knee is about 20 ms at 1,300 req/s.

- Check **Time waiting for a connection** in Grafana (the pool). See FinCoreDBPoolSaturated.
- Check **p99 by route**. A single route points to one query; all routes point to CPU or the database.
- The load-test report (`docs/performance`) explains the known limits: CPU, then pool size, then row locks.

## FinCoreDBPoolSaturated
**Warning.** Requests spend more than 0.5 s per second waiting for a
database connection.

- Raise `DB_MAX_CONNS`: 20 halved p99 near the knee in the load test. Keep it
  well under PostgreSQL's `max_connections` across all replicas.
- If the pool is busy because queries are slow, find them first with `pg_stat_activity` and `pg_stat_statements`.

## FinCoreOutboxStuck
**Critical.** The oldest undelivered event is more than 10 minutes old. It is
the same situation as FinCoreOutboxLagging below, only worse; it inhibits the
lagging alert. Start with "Is the worker up?".

## FinCoreOutboxLagging
**Warning.** The oldest undelivered event is more than 1 minute old.
Notifications are late. Money is not affected: payments commit before
events are delivered.

- Is the worker up? (FinCoreWorkerDown inhibits these.)
- Is it keeping up? Compare **Events handled** with the payment rate. One worker
  delivers about 1,000 events per second. Run more workers if needed:
  `FOR UPDATE SKIP LOCKED` makes that safe.
- Are events failing? See FinCoreOutboxFailingEvents.

## FinCoreOutboxFailingEvents
**Warning.** Events keep failing for 15 minutes and are retried with backoff.

- `SELECT id, event_type, attempts, last_error, next_attempt_at FROM outbox_events WHERE processed_at IS NULL AND last_error IS NOT NULL ORDER BY created_at LIMIT 20;`
- `last_error` says why: for example, an unknown event type (deploy the
  handler), or an invalid payload (a bug in the producer). A failing event
  never blocks the others.

## FinCoreOutboxBacklogUnknown
**Warning.** The worker cannot run its backlog query, so the lag alerts are
blind. This is usually the database or a permissions change for `fincore_app`
on `outbox_events`.

## FinCoreWebhooksStuck
**Critical.** Webhook deliveries are due and nobody is sending them. Payments
and in-app notifications are unaffected; merchants are not being told.

- Is the worker up (FinCoreWorkerDown)? The senders run inside it.
- `SELECT count(*), min(next_attempt_at) FROM webhook_deliveries WHERE status = 'pending' AND next_attempt_at < now() - interval '2 minutes';`
- Worker logs: `webhook sender failed` means the claim query fails (database,
  or a permissions change for `fincore_app` on `webhook_deliveries`).
- Many slow receivers can use up the senders; raise `WEBHOOK_SENDERS`.

## FinCoreWebhookErrorsHigh
**Warning.** More than half of all webhook attempts have failed for 30 minutes.

- `SELECT last_error, count(*) FROM webhook_deliveries WHERE status = 'pending' AND last_error IS NOT NULL GROUP BY 1 ORDER BY 2 DESC LIMIT 10;`
- The same DNS, TLS or connection error across many hosts means our egress is
  broken. Check the worker's network, DNS and CA certificates.
- If it is one large merchant, the alert will clear as their deliveries
  give up. Their delivery log shows them the errors, and they can resend
  once their receiver is fixed.

## FinCoreEmailsStuck
**Warning.** Emails (receipts and security alerts) are due and nobody is
sending them. Payments, notifications and webhooks are unaffected.

- Is the worker up (FinCoreWorkerDown)? The email senders run inside it,
  and only when `SMTP_ADDR` is set (the log says `email is off` otherwise).
- `SELECT kind, count(*), min(next_attempt_at) FROM email_messages WHERE status = 'pending' AND next_attempt_at < now() - interval '2 minutes' GROUP BY 1;`
- Worker logs: `email sender failed` means the claim query fails (database,
  or a permissions change for `fincore_app` on `email_messages`).
- A mail server that accepts connections and then stalls holds a sender for
  30 seconds per message; raise `EMAIL_SENDERS` while fixing it.

## FinCoreEmailErrorsHigh
**Warning.** More than half of all email attempts have failed for 30 minutes.
Every email goes through our SMTP relay, so this is ours to fix.

- `SELECT last_error, count(*) FROM email_messages WHERE last_error IS NOT NULL AND created_at > now() - interval '1 hour' GROUP BY 1 ORDER BY 2 DESC LIMIT 10;`
- `the SMTP server does not offer STARTTLS`: the relay (or something in
  front of it) stopped offering TLS. Do not switch to `SMTP_TLS=none`
  outside a private network: fix the relay.
- `5xx` replies such as `535 authentication failed`: credentials changed;
  update `SMTP_USERNAME`/`SMTP_PASSWORD`. Refused messages fail at once and
  are not retried.
- Connection errors: the relay is down or unreachable from the worker.
  Temporary failures retry for 24 hours, so nothing is lost if it returns
  in time.

## FinCoreStreamLagging
**Warning.** A payment event has waited more than 5 minutes to reach NATS
JetStream (ADR 0018). Payments themselves are fine: events wait in
`stream_messages` and nothing is lost. Consumers (live scoring) are behind.

- Worker metric `fincore_stream_connected`: 0 means the worker cannot reach
  NATS. `docker compose -f devops/docker-compose.yml ps nats` and its logs.
- `SELECT last_error, count(*) FROM stream_messages WHERE status = 'pending' GROUP BY 1;`
  - `Authorization Violation`: `NATS_WORKER_PASSWORD` differs between the
    worker and NATS.
  - `maximum bytes exceeded` / `insufficient resources`: the NATS volume is
    full (`max_file_store` in `nats.conf`).
  - `nats: no response from stream`: the stream was deleted; the worker
    recreates it on its next attempt.
- Once NATS is back the backlog drains by itself (retries back off to 1
  minute at most).

## FinCoreLiveScoringDown
**Warning.** The AI service has not been reading from NATS for 10 minutes.
Advisory only: payments are unaffected, flags arrive late.

- AI service logs: `live scoring: not reading from NATS, retrying: ...`.
  - `Authorization Violation`: `NATS_AI_PASSWORD` differs between the AI
    service and NATS.
  - `consumer not found` / `stream not found`: the worker creates both on
    its first publish; make a payment, or check FinCoreStreamLagging.
- Messages wait in the stream (7 days, 256 MiB) and are scored on return.

## FinCoreLiveScoringBehind
**Warning.** More than 500 payments have waited 15 minutes to be scored.

- If `fincore_ai_live_events_total{result="error"}` is rising, scoring keeps
  failing and retrying: check the AI service's database connection
  (`/readyz`) and its logs.
- Otherwise scoring is too slow for the traffic: one sender with a very
  long history is the usual cause (each payment reads 30 days of it).

## FinCoreCredentialAttack
**Warning.** Rate limits have been refusing more than 0.2 credential
attempts per second for 10 minutes: bad tokens per IP, or password attempts
per account or per IP. The limits are holding (ADR 0006, 0008); this alert is for visibility.

- See who and where: `SELECT ip_address, action, count(*) FROM audit_log WHERE action IN ('auth.failure', 'auth.login') AND outcome = 'FAILURE' AND created_at > now() - interval '1 hour' GROUP BY 1, 2 ORDER BY 3 DESC LIMIT 20;`
- Refusals beyond the limit are not audited by design; the metric counts them.
- A targeted account's *password* login stays throttled while the attack
  continues (ADR 0008, trade-off). Its API tokens and sessions keep working.

---

# SLO alerts (ADR 0010)

Two SLOs, judged over 30 days on API traffic (`/api/v1/*`; health checks do
not count):

| SLO | Objective | Error budget (30 days) |
|---|---|---|
| Availability | 99.9% of requests do not fail with 5xx | 0.1%, about 43 minutes of total outage |
| Latency | 99% of requests are answered within 100 ms | 1% of requests |

Grafana → **FinCore SLOs** shows the budget left and how fast it is burning.
A *fast* burn pages (the budget would be gone within days); a *slow* burn
is a ticket (it would be gone before the month ends). A fast burn suppresses
its slow alert.

## FinCoreAvailabilityBudgetBurnFast
**Critical.** API requests are failing with 5xx at 14× the sustainable rate
or more (or 6× for 6 hours). The cause is almost always one of the
availability alerts: FinCoreDatabaseUnavailable, FinCoreHigh5xxRate, or a
deploy. Start with **Responses by status** in Grafana and the API logs.
When it resolves, check **Budget left**: a large spend may be worth a short
post-mortem.

## FinCoreAvailabilityBudgetBurnSlow
**Warning.** A small but steady error rate (for example 0.3–1%) will use up
the month's budget. That is not an outage, but something is consistently failing: one
route, one client, a retry loop that always gets 503. Use **p99 by route**
and **Responses by status**, and the 500/503 logs for that route.

## FinCoreLatencyBudgetBurnFast
**Critical.** At least 14% of requests take longer than 100 ms (normal p99 is about 3 ms).
Check FinCoreDBPoolSaturated, lock contention (a hot account), and CPU. The
load-test report (`docs/performance`) describes the known limits and what moves them.

## FinCoreLatencyBudgetBurnSlow
**Warning.** Slightly too many slow requests over days. This is often growth
approaching the knee (~1,300 req/s on the reference laptop) or one slow
route. Compare traffic against `docs/performance`, and plan capacity
(`DB_MAX_CONNS`, CPU, more replicas) before it becomes a fast burn.
