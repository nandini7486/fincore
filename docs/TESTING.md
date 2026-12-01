# Testing FinCore

The money path is never mocked. Every database test runs against a real
PostgreSQL, in its own throwaway database, as the restricted `fincore_app`
role (the API's real privileges). CI runs everything on every push.

## How to run

```sh
cd backend
export FINCORE_TEST_DATABASE_URL=postgres://fincore:fincore_local_dev@localhost:5432/fincore?sslmode=disable
go vet ./...
go test -race ./...            # unit, integration, concurrency, failure tests

cd ..
FINCORE_ADMIN_DATABASE_URL=$FINCORE_TEST_DATABASE_URL devops/scripts/smoke.sh   # end-to-end gate
```

## The gate before every new phase

Before work on a new phase starts, all of the following must pass on `main`.
`devops/scripts/gate.sh` runs them in order and prints each step's result:

1. `gofmt`, `go vet`, `go mod tidy -diff`
2. `go test -race ./...`
3. Migration round trip (`migrate reset`, `up`, `status`) on an empty database
4. `devops/scripts/smoke.sh`: builds the real binaries, creates a fresh database,
   starts the server and exercises every endpoint over HTTP (auth, accounts,
   top-ups, payments, simultaneous duplicate requests, history pagination,
   notifications delivered by the real worker), then runs `fincorectl
   reconcile` and checks that no token reached the API or worker logs

5. `devops/scripts/compose-check.sh`: builds the Docker image, starts the
   full Compose stack and checks it as an operator would (release-step
   migrations, non-root distroless containers, least-privilege database
   login, metrics on internal ports only, reconcile, graceful stop, restart)

6. `devops/scripts/monitoring-lint.sh`: generated files current, promtool
   config/rules/rule unit tests, amtool config
7. `devops/scripts/monitoring-check.sh`: the stack with monitoring; every
   dashboard query valid against live data; real alerts (worker down, books
   unbalanced) fire into Alertmanager and resolve

8. `ai-service`: ruff, `mypy --strict`, pytest; `devops/scripts/ai-check.sh`
   (containers with the Go API)

CI runs 1-8 on every push and pull request.

## Test layers

| Layer | Where | What it proves |
|---|---|---|
| Unit | `money`, `idempotency`, `ids`, `payments` (error mapping), `auth` | Parsing, hashing, cursor and ID validation; fuzzed money round trip |
| Integration | every package with a `testdb` | Each rule against real PostgreSQL, constraints and grants |
| HTTP | `internal/httpapi` | Every endpoint, status code and response shape through the real router |
| Security | `httpapi/security_test.go` | Every registered route requires a bearer token; admin routes return 403 to users |
| Concurrency | `payments`, `httpapi/idempotency_test.go`, `httpapi/stress_test.go` | No overdraft, no deadlock, duplicates move money once |
| Failure | `httpapi/failure_test.go`, `payments` lock-timeout test | Nothing partial survives a failure; retries are safe |
| Outbox and worker | `outbox`, `notifications`, `payments/events_test.go` | Events exist iff money moved; delivery, retries, competing workers, crash redelivery, idempotent consumer |
| Process | `cmd/api/process_test.go`, `cmd/worker/process_test.go` | The real binaries killed or shut down mid-work behave correctly |
| Reconciliation | `reconcile`, plus after every payments test | The books balance; five corruption types are caught |
| Metrics | `platform/metrics`, `httpapi/metrics_test.go`, `cmd/worker/process_test.go` | Route-pattern labels (random URLs add no series), 401s visible, in-flight gauge returns to 0, outbox backlog/lag read from the database, `/metrics` not on the public router |
| End-to-end | `devops/scripts/smoke.sh` | The real binaries work together |
| Load | `devops/scripts/loadtest.sh` | Correctness under load (0 unexpected responses, clean reconcile) and the steady p99 guard; see [performance](performance/README.md) |
| Adversarial | `httpapi/adversarial_test.go`, `httpapi/outage_test.go`, `migrations/concurrent_test.go`, `platform/httpx` | Hostile inputs never reach money code and never write: JSON smuggling, malformed bodies, 30 hostile amounts, hostile path IDs, keys, credentials, pagination; treasury unreachable; overflow fails atomically; database unreachable → fast 503; concurrent migrations; bounded cost of unauthenticated requests |
| Authentication | `internal/auth` (password, JWT), `httpapi/session_test.go`, `migrations`, `smoke.sh`, `compose-check.sh` | argon2id policy, bounded and tamper-proof; hostile JWTs refused; rotation, reuse ends every session, concurrent refresh gives exactly one success, immediate revocation, live roles, indistinguishable and equal-time login failures, no secrets in logs |
| Login abuse | `httpapi/abuse_test.go`, `auth/policy_test.go`, `audit`, `smoke.sh`, `compose-check.sh` | Per-account throttling across IPs, exact under concurrency, no oracle; password change incl. concurrent changes; NFKC policy; hostile auth inputs; NUL cannot evade the audit log |
| AI service | `ai-service/tests` (pytest, ruff, mypy --strict), `ai-check.sh` | Hostile tokens; every write refused (privileges hold with read-only off); only minimal views visible; exact analytics on seeded data; revocation and roles live; Go-issued token works and Go logout-all revokes it; read-only login and public-key-only from outside; account profiles equal an independent computation on generated history, to the microsecond at window edges |
| Anomaly detection | `ai-service/tests/test_anomaly.py`, `ai-check.sh` | Every feature on hand-made sequences at exact edges; no look-ahead (pure and on the database); scored against ground-truth labels (P@k ≥ 0.65, every anomaly kind and ≥ 90% of incidents found); window edges on payments; strict parameters; row cap refuses instead of truncating; ranks inside the real image |
| Synthetic history | `internal/synthetic`, `cmd/fincorectl/seed_test.go`, `ai-check.sh` | Deterministic (golden digest, shift invariance); an independent rule oracle over 8 configs; **replayed through the real payment code with identical outcomes**; loads only into an empty database, atomically, reconciled inside the transaction (corrupted plans rolled back); one of 4 concurrent loads wins; truthful anomaly labels |
| SLOs | promtool (each burn-rate pair isolated, exact budget maths), `loadtest.sh MONITORING=1` | Burn alerts fire exactly when each pair should and stop when errors stop; under real load Prometheus' request count equals k6's exactly, p99 agrees, no alert fires, budgets stay full |
| Monitoring | `devops/monitoring/prometheus/tests` (promtool), `monitoring-lint.sh`, `monitoring-check.sh`, `metrics` + `cmd/worker` (reconcile metrics) | Every alert fires when it should and not on noise (rendered text asserted); every dashboard query valid; worker-down and books-unbalanced alerts end to end into Alertmanager; a tampered balance is detected by the real worker |
| Rate limiting | `internal/ratelimit`, `httpapi/ratelimit_test.go`, `compose-check.sh` | Exact burst/refill on a fake clock, memory bound, LRU never resets a busy key, concurrency-exact; unaudited refusals; valid tokens never blocked by IP; refused payments keep their key; no auth bypass |
| Deployment | `devops/scripts/compose-check.sh` | The image and Compose stack work; the app login cannot modify ledger/audit rows (checks confirmed to fail when run as the owner) |

## Review findings (2026-12-01, Phase 10b)

Four independent reviews covered the money path, HTTP/auth, the AI service
and the architecture. Each flaw was proven by a failing test first. The
regression test below fails on the old code and passes on the fix.

| Finding | Severity | Fix | Regression test |
|---|---|---|---|
| A refresh racing logout-all or a password change issued a token that survived it. A thief refreshing in a loop outlived the victim's password change | **High** | `Refresh` locks the user row first, like `RevokeAll` | `TestRefreshRacingLogoutAllLeavesNoSession` (interleaving forced with a row lock) |
| A handler error cut mid-`₹`, or containing NUL, could not be stored. The event stayed first in the queue, so **no notification was delivered for anyone** | **High** | Error text cleaned and cut on a character boundary | `TestUnstorableHandlerErrorDoesNotBlockTheQueue` |
| `fincore_app` could `UPDATE` any column: a payment's amount or status, a user's role, an account's owner | High (blast radius of any SQL bug) | Column-level grants (migration 13) | `migrations`: 9 statements denied, the code's own updates allowed |
| The ₹1 crore limit lived only in the HTTP parser; `payments` and the database accepted 10^15 paise | Medium | Checked in `payments`, plus a database `CHECK` | `TestAmountOutsideLimitsIsRefusedAndWritesNothing`, migration test |
| Upper-case account IDs: the owner's own account was "not found" | Low | IDs lower-cased in `payments` | `TestAccountIDsAreCaseInsensitive` |
| A `payment.succeeded` event for a FAILED payment went unnoticed by reconcile | Medium | Reconcile check 5 | 3 new corruption cases |
| Repeated logouts with one token wrote one audit row each, without limit | Medium | Audit only a logout that ended a session | `TestRepeatedLogoutIsAuditedOnce` |
| One IPv6 client (a /64) had 2^64 failure buckets | Medium | Limit key is the /64 | `TestAuthFailureLimitKeysIPv6On64`, `TestClientKey` |
| Odd-hour anomalies: after the first night payment, the rest stopped looking unusual | Medium (model quality) | Night history from earlier days only | `test_night_unusual` |
| Burst labels named already-paid payees as "new"; no ordinary payment ever happened at night, which flattered the model | Medium (evaluation honesty) | "New" means never paid; 2% ordinary night activity | `TestLabelsAreTruthful` |
| The anomaly endpoint held a pool connection through seconds of CPU work, so 5 concurrent calls starved every endpoint | Medium | Connection released before scoring; one ranking at a time; cap 100k rows | `test_one_ranking_at_a_time_and_no_connection_held_while_scoring` |
| Parallel migrations on a fresh cluster: two databases creating the cluster-wide `fincore_ai` role at once, one failed (`pg_authid_rolname_index`). Seen once in CI | Medium (flaky CI; two environments migrating on one cluster) | Role creation tolerates a concurrent creator | `TestRoleCreationIsSafeUnderConcurrency`: old migrations fail with the CI error |
| A non-UUID token subject gave a `500` on the AI service | Low | Subject must be a user ID | 2 new hostile tokens |
| `gate.sh` passed with failing mypy or pytest (`\| tail`, no `pipefail`); DB tests skipped silently if CI lost the URL; log checks passed on missing logs | Medium (false green) | `pipefail`; `FINCORE_REQUIRE_DB`; logs checked to exist first | Run by hand: without the URL, both suites fail |

Tried and **not** broken:
- concurrent transfer storms (no overdraft, no deadlock)
- expired-key takeover races
- JWT algorithm confusion
- strict-JSON smuggling
- IDOR through every handler
- cursor tampering
- SQL injection in the AI service
- its read-only role

Measured and kept: plain rules versus the Isolation Forest, in [ADR 0013](decisions/0013-anomaly-detection.md).

Still open (decisions, not bugs):
- A per-IP attempt limit before password hashing would stop one client
  keeping every argon2 slot busy, but it conflicts with ADR 0008's "an IP
  never blocks a correct password".
- The rate limits are per API instance.

## Adversarial findings (2026-11-29)

Tests written to break the system, run before any fix. What they found:

| Finding | Severity | Fix | Proof |
|---|---|---|---|
| Duplicate `"amount"` key: API charged ₹900.00 while the first value said ₹1.00. Case-variant keys (`AMOUNT`) and a trailing `}`/`]` were also accepted | **Critical** (request smuggling between a gateway/log and the ledger) | Strict decoder ([ADR 0005](decisions/0005-strict-json-request-bodies.md)) | 7 of 9 smuggling cases fail on the old decoder, all pass now; 3 mutations caught |
| Two `migrate up` at once on an empty database: one failed part-way (`duplicate key … pg_type_typname_nsp_index`) in 3 of 5 runs | High (a deploy or replica start fails) | goose PostgreSQL session lock (advisory lock) | 30/30 races of 4 runners pass; removing the lock is caught |
| Database unreachable: every route answered `500 INTERNAL` | Medium (clients could not tell a safe retry from a bug) | `503 DATABASE_UNAVAILABLE` + `Retry-After` for connection failures, centrally | Unit test with a real `ConnectError`, router test, compose outage test |
| `?limit=5&limit=500` used the first value silently | Low (parameter pollution) | Repeated `limit`/`cursor` → `400` | Mutation caught (with two *valid* cursors) |
| Each unauthenticated request writes one row to the append-only audit log | Known limitation in V1 | **Fixed in 7a:** failures beyond 20 per IP are refused unaudited ([ADR 0006](decisions/0006-rate-limiting.md)) | 53 bad tokens → 3 audit rows (unit); 40 → 20 in the deployed stack |
| NUL byte anywhere in a request made the audit insert fail (`jsonb` rejects it): the request left **no audit row** | **High** (audit evasion; since Phase 2, found in 7c) | `audit.Write` sanitizes every string (NUL/invalid UTF-8 → U+FFFD) | 3 NUL requests wrote 0 rows before, 3 after; mutation caught |
| NUL in the login email → `500` | Low | Treated as invalid credentials, same cost | Hostile auth input test |
| 4 script checks of the form `! producer \| grep -q x` (or `producer \| grep -q`) under `pipefail`: grep exits early, the producer gets SIGPIPE, the result flips. compose-check's "no token in logs" **passed even with a token in the log** (since 6a) | High (a check that cannot fail) | Capture output first, then grep | Simulated log with a token: old form passes, new fails; real negative controls: planted `fct_` in the API log, owner login, Grafana downloads all now fail |
| Grafana downloaded plugins from the internet at startup (22 log lines), despite the documented "nothing leaves the machine" | Medium (privacy claim false) | `GF_PLUGINS_PREINSTALL_DISABLED` | Standalone 22 → 0; monitoring-check fails without the setting |

Checked and found safe: Unicode digits, NUL bytes, exponents and other
hostile amounts (ASCII-only parser); SQL-shaped and malformed path IDs
(uniform `404`); treasury as sender, receiver or top-up target; self-payment;
tokens in query strings, cookies, other schemes, or duplicated headers; a
BIGINT-overflowing credit (rolled back atomically; `500` is kept for this
impossible-in-practice invariant breach); PostgreSQL stopped and restarted
under the running stack (no crash, automatic recovery, nothing lost).

## Failure scenarios

Each scenario is injected in the middle of a real payment. After it, the test
checks that no transfer, ledger entry, idempotency record or audit record
survived, the balance is unchanged and reconciliation passes. Then it retries
with the same `Idempotency-Key` and expects a fresh `201`, charged once.

| Scenario | How it is injected | Result |
|---|---|---|
| Audit write fails | `REVOKE INSERT ON audit_log` | `500`, everything rolled back |
| Ledger write fails | `REVOKE INSERT ON ledger_entries` | `500`, everything rolled back |
| Business-rule failure with the ledger broken | `REVOKE INSERT ON ledger_entries` | `422` still recorded (a FAILED payment needs no ledger) |
| Database connection lost mid-transaction | `pg_terminate_backend` while the payment waits on a lock | `500`; PostgreSQL rolls back; pool recovers |
| Client disconnects mid-payment | request context cancelled while waiting on a lock | `499` logged as a warning, not an error; rolled back |
| Lock held too long | another session holds the account row | `503` + `Retry-After` after ~2s; nothing committed |
| Rollback past the treasury seed with payments present | `migrate reset` | refused with a clear message; nothing changed |
| **Server process killed** (`kill -9`) mid-payment | real binary, `SIGKILL` while the payment waits on a lock | client gets a connection error; PostgreSQL rolls back (no `COMMIT` was sent); after restart the same key charges once |
| Worker dies mid-handler | `pg_terminate_backend` during the handler | handler's write and the processed mark both rolled back; no failure recorded; redelivered exactly once |
| Event redelivered | `processed_at` reset to NULL, twice | still exactly one notification (`UNIQUE (event_id)`) |
| Handler fails / panics / unknown event type | test handlers | writes rolled back via savepoint; `attempts`, `last_error`, backoff recorded; other events still delivered |
| **Graceful shutdown** (`SIGTERM`) mid-payment | real binary, `SIGTERM` while the payment waits on a lock | new connections refused at once; the in-flight payment commits (`201`); exit code 0 |

## Every status code is tested

| Status | Meaning | Tested in |
|---|---|---|
| `200` | Read succeeded | `accounts_test`, `history_test`, `router_test` |
| `201` | Created | `accounts_test`, `payments_test`, `idempotency_test` |
| `201` + `Idempotent-Replayed` | Replay of a completed request | `idempotency_test` |
| `400` | Invalid input or missing `Idempotency-Key` | `accounts_test`, `payments_test`, `history_test`, `idempotency_test` |
| `401` | Missing or invalid token | `router_test`, `security_test` (every route × 6 bad credentials) |
| `403` | Authenticated, wrong role | `payments_test`, `security_test` |
| `404` | Not found or not yours (same response) | `accounts_test`, `payments_test`, `history_test`, `router_test` |
| `405` | Wrong method | `router_test` |
| `409` | `Idempotency-Key` reused for a different request | `idempotency_test` |
| `422` | Business rule failed, stored as FAILED | `payments_test`, `idempotency_test` |
| `499` | Client disconnected (logged only) | `failure_test` |
| `429` + `RATE_LIMITED` | Rate limit; `Retry-After` set | `httpapi/ratelimit_test.go`, `compose-check.sh` |
| `500` | Unexpected failure, rolled back | `failure_test`, `middleware_test` (panic) |
| `503` | Lock or statement timeout, safe to retry | `idempotency_test`, `payments` (`ErrBusy`) |
| `503` + `DATABASE_UNAVAILABLE` | Database unreachable; safe to retry | `outage_test`, `platform/httpx`, `compose-check.sh` |

## How we know the tests work

A test that cannot fail proves nothing. Key tests were checked by breaking the
code on purpose and confirming they fail (mutation testing):

| Deliberate break | Caught by |
|---|---|
| Remove `FOR UPDATE` from the account lock | concurrent overdraft test (the DB `CHECK` then also blocks it) |
| Credit the receiver 1 paisa too much | reconciliation after every payment test |
| Drop the `id` tie-breaker from the history cursor | timestamp-tie pagination test (returned 1 of 5) |
| Naive "check then insert" idempotency | deterministic in-flight duplicate test (10/10 runs) |
| Remove the auth middleware / add an unprotected route | route-walking security test |
| Drop the receiver-account match in reconciliation | "credit posted to the wrong account" test |
| Ignore a failed audit write | audit-failure rollback test (got `201`, want `500`) |
| `srv.Close()` instead of graceful `srv.Shutdown()` | graceful-shutdown test (in-flight payment cut off) |
| Commit the idempotency claim in its own transaction first | kill test (orphaned claim would block every retry) |
| Notification insert without `ON CONFLICT DO NOTHING` | redelivery test (consumer not idempotent) |
| No rollback of a failed handler's writes | retry test (the failed attempt's write survived) |
| Outbox event written for failed payments too | event test (an event for money that never moved) |
| Notifications query without `WHERE user_id = $1` | notifications endpoint test (users would see each other's notifications) |
| Notifications cursor without the `id` tie-breaker | notifications tie test (returned 1 of 5) |
| Worker query without `SKIP LOCKED` | competing-workers test (workers queue behind one lock instead of taking different events) |
| Synthetic generator: each payment rule broken, reordered or off by one; loader without its emptiness guard, lock, treasury update or in-transaction reconcile (17) | rule oracle, differential replay, load tests: 17 of 17 ([ADR 0012](decisions/0012-synthetic-payment-history.md)) |
| Account profile: percentiles, window edges, new-counterparty rule, sums, sign, ID strictness, admin check (17) | independent-computation tests: 17 of 17 |
| Anomaly detection: look-ahead, 10-minute/3-hour edges, payee and inbound rules, night rule, subsample size, noisy feature, reversed ranking, truncation, inclusive `to`, Unicode `limit`, admin check (18) | feature unit tests, ground-truth quality test, endpoint tests: 18 of 18 ([ADR 0013](decisions/0013-anomaly-detection.md)) |

One lesson is recorded in [ADR 0003](decisions/0003-idempotency-claim-inside-the-transaction.md):
a concurrency test that relies on random timing caught the naive idempotency
bug only 4 times in 30, so concurrency tests here force the interleaving
(by holding a lock) instead of hoping for it.
The same lesson came back in 9b: random microsecond timestamps never land on
a window edge and random amounts never equal the balance, so three window
mutations and an off-by-one in the funds rule first went unnoticed. The tests
now put window edges exactly on payments, and the generator sometimes spends
the exact balance.
The competing-workers test was first written the hopeful way and still passed
with `SKIP LOCKED` removed; it now holds every worker at a barrier until all of
them have an event at once, which only `SKIP LOCKED` makes possible.
