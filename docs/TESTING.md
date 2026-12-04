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
`devops/scripts/gate.sh` runs them in order, prints each step's result and
fails if any step fails. CI runs the same steps on every push and pull request.

1. `gofmt`, `go vet`, `go mod tidy -diff`
2. `go test -race ./...`
3. Migration round trip (`migrate up`, `reset`, `up`, `status`) on an empty database
4. `smoke.sh`: the real binaries on a fresh database, every endpoint over
   HTTP, notifications delivered by the real worker, `fincorectl reconcile`,
   and no secret in any log
5. `compose-check.sh`: the image and Compose stack checked as an operator
   would (release-step migrations, non-root distroless containers, separate
   least-privilege logins for API and worker, internal-only metrics, graceful
   stop and restart, a database outage)
6. `ai-service`: ruff, `mypy --strict`, pytest; `ai-check.sh` (containers with
   the Go API)
7. `frontend`: `npm ci`, eslint, `tsc` (strict), Vitest unit and component
   tests, build; `web-check.sh`: the dashboard behind nginx with the real API
   and worker, and two Playwright browsers (a payment appears live in the
   other one)
8. `monitoring-lint.sh`: generated files current, promtool config, rules and
   rule tests, amtool config
9. `monitoring-check.sh`: every dashboard query valid against live data; real
   alerts (worker down, books unbalanced) fire into Alertmanager and resolve

The load test (`devops/scripts/loadtest.sh`, [performance](performance/README.md))
is run by hand.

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

Still open: the rate limits are per API instance (in memory).

### Follow-up (Phase 10c): the reviewers' remaining findings

| Finding | Fix | Regression test |
|---|---|---|
| Over-limit logins still ran argon2id; one client could keep every hashing slot busy | Per-IP attempt limit checked **before** hashing ([ADR 0008 amendment](decisions/0008-login-abuse-protection.md)) | `TestLoginAttemptsPerIPAreLimitedBeforeHashing` (20 refusals well under the time of one hash) |
| The AI login could create temporary tables (PUBLIC keeps TEMPORARY), and the read-only test accepted "relation does not exist" | `REVOKE TEMPORARY … FROM PUBLIC` (migration 14); the test requires a privilege error for every write with read-only switched off | `test_privileges_alone_refuse_every_write`, which fails without migration 14 |
| Nothing in the database stopped a top-up from a user account, a transfer from the treasury, a half-stored idempotency response, or the unused `PROCESSING` status | Trigger and `CHECK`s (migration 14) | 8 new migration tests |
| A panic after part of a response was written appended a JSON error to it | The connection is aborted instead | `TestRecovererAbortsAfterAPartialResponse` |
| Balances, payments and tokens could be cached; no `nosniff` | `Cache-Control: no-store` and `X-Content-Type-Options: nosniff` on every response | `TestEveryResponseIsNotCacheableOrSniffable` |
| A malformed top-up account ID with a bad body gave `400`, not the uniform `404`; logout ignored "login not configured" | Path checked first; logout answers `503` like login | `TestTopUpMalformedAccountIsNotFoundBeforeBodyChecks`, `TestLoginDisabledWithoutSigningKey` |

The simplifications:
- Password change moved from the handler into `auth.ChangePassword`.
- A rule failure is now a FAILED payment returned as a value, not an error type.
- One database pool interface replaces three.
- A smaller synthetic generator.
- Shared helpers for the stack-check scripts.
- Shorter ADRs, and the archived blueprint.

None of these changed behaviour; the same suites pass before and after.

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
| Notification commits after a newer one was streamed | two transactions, the earlier-stamped one committed last | both delivered, neither twice on one stream |
| Notification listener connection killed | `pg_terminate_backend` on the LISTEN session | hub reconnects; the next notification still arrives |
| Token revoked while a stream is open | logout-all | `event: end` (reauthenticate) at the next heartbeat; stream closed |
| Stream open past the server's read and write timeouts | 300 ms timeouts, stream held 700 ms | still delivering (per-write deadlines) |
| **Graceful shutdown** (`SIGTERM`) mid-payment | real binary, `SIGTERM` while the payment waits on a lock | new connections refused at once; the in-flight payment commits (`201`); exit code 0 |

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
| Dashboard: refresh not single-flight, a new key after a `503` or on every click, no de-duplication (stream or list), lone `\r` at a chunk end, no `Last-Event-ID`, three decimals allowed, token kept after sign-out, session kept after a refused refresh (10) | frontend tests: 10 of 10. The list de-duplication first survived: the stream already de-duplicates, but the first list load and the stream overlap, and a test now covers that ([ADR 0015](decisions/0015-dashboard.md)) |
| VAPT (Phase 11d): every finding, by running the new checks on the code before the fixes | web-check: 11 checks failed, ai-check: 2, covering all six findings. One check could not fail (nginx cannot write its HTML directory anyway) and was replaced by one on its config directory ([report](security/vapt-2026-12.md)) |
| Webhooks: connect-time address check off; private, CGNAT and IPv4-mapped ranges allowed; redirects followed; environment proxy used; signature without timestamp; no age check; http or single-label hosts allowed; endpoint limit counted before the lock; removal without owner check or leaving deliveries pending; fan-out to every user, or not idempotent; removed endpoint still sent; no backoff; never gives up; no lease; only the first outbox handler runs (20) | webhook, API and outbox tests: 20 of 20 ([ADR 0016](decisions/0016-webhooks.md)). Two first survived and the tests were fixed: netip's predicates unwrap `::ffff:` addresses but prefix checks do not, so a mapped CGNAT address needed its own case; and net/http reads the proxy environment once per process, so the proxy test now also checks the transport's setting |
| Webhook operations (12b): owner check off; resend of any status, to a removed endpoint, through another endpoint, or keeping the old window; rotation dropping the old secret at once; sender ignoring the previous secret, or using it forever; give-up from `created_at`; log listing every endpoint, or paging without the `id` tie-breaker; overdue gauge counting every pending delivery; error alert without its traffic floor; stuck alert after 1 minute; dashboard keeping the secret on screen, offering resend for every delivery, removing without confirmation (17) | webhook, API, metrics, promtool and frontend tests: 17 of 17. The paging tie-breaker first survived: every test delivery had its own `created_at`, but rows written in one transaction share one, and a test now pages through equal timestamps |
| Email (13a): addresses accepting any character, C0 controls only, display names or lists; names keeping line breaks, direction overrides or Unicode separators; an invalid address queued as pending; the header check, subject encoding or CRLF normalisation removed; receipts ignoring the setting (receiver, sender, top-up); queueing not idempotent; email-off leaving security events unhandled; STARTTLS skipped when the mode is empty or not offered; 4xx permanent or 5xx temporary; no deadline; shutdown not ending a stuck conversation; permanent refusals retried; never giving up; shutdown recorded as a failure; a bad stored address retried forever; password change, token reuse or a new webhook not emailed; a missing preference taken as false; overdue gauge counting all; error alert without its traffic floor; the dashboard switch not put back on failure; `SMTP_FROM` accepting separators (34) | email, SMTP, auth, API, config, metrics, promtool and frontend tests: 34 of 34. **Two real bugs found:** Go's `net/mail` accepts U+0085 (NEL) and U+2028/U+2029 in an unquoted address; the control-character check stopped NEL but no test covered it, and the separators got through. Addresses are now printable ASCII only. Two mutations were themselves wrong at first (one did not compile, one was equivalent: `ON CONFLICT DO NOTHING` without a target still skips duplicates) and were rewritten |
| NATS and live scoring (13b): queueing not idempotent; unknown payload fields, a top-up as a payment, another currency or a zero amount accepted; NATS-off still queueing; no `Nats-Msg-Id`; publish not bound to the stream; a deleted stream not recreated; waiting out the timeout while disconnected; a short duplicate window; the AI consumer given top-ups; `Prepare` giving up; the claim not hiding the message; no backoff; shutdown recorded as a failure; errors stored raw; "published" not recorded; the worker allowed to read events or the AI user the worker's replies (nats.conf); credentials in `NATS_URL` (Go and Python); the backlog gauge counting published events; three alert rules weakened; the envelope parser accepting extra fields, a bool amount, `schema: true`, another currency or any size; the database not checked against the message; history only one way or one day; redeliveries rescored; database errors terminating; a retried payment kept as seen; invalid messages acknowledged; the flag list unbounded; the endpoint open to users; shutdown waiting on NATS (41) | stream, NATS config, config, metrics, promtool and Python tests: 41 of 41. Two survived the first run and one mutation did not compile; each led to a stronger test (a second stream capturing the subject; draining stale permission errors before a subscribe check). **A real security bug found:** with one NATS account and subject permissions, the AI user could make NATS write into the payment stream by putting a stream subject in a pull request's reply. Fixed with two accounts; the test stays |
| Cross-tenant and method tampering: an `X-HTTP-Method-Override` middleware, account lookup without its owner check, payment lookup without its parties check, an extra `PUT /payments/{id}` route (4) | route-walking tenancy tests: 4 of 4. The extra `PUT` route first survived: it still refused other users' accounts, so it was no tenancy bug, but nobody had reviewed it. `TestRouteListIsReviewed` now fails on any new route or method ([report](security/vapt-2026-12.md)) |
| Sign-in and sign-out: session not checked on requests, rotation extends the session, no retry window, replaced token not marked, sign-out without the user lock, `sid` optional, late reuse ignored after expiry; dashboard: stale request retried, late refresh or sign-in answer kept, "sign out everywhere" ends on failure, duplicate tab not detected, offline reload shows sign-in, sign-out waits for the server (14) | Go session tests, frontend sign-out tests: 14 of 14. One more first survived: a generation check in the retry path was redundant (`send` already checks), so it was removed and the real check mutated instead |
| Notification stream: no overlap window, no per-write deadline, no re-auth on heartbeat, no NOTIFY, no user filter, no per-user limit, no de-duplication, shutdown ignored (8) | stream tests: 8 of 8 ([ADR 0014](decisions/0014-live-notifications-over-sse.md)) |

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
Phase 11a added two more:
- **A delivery test that passed for the wrong reason.** The live-delivery test
  first ran with a 200 ms heartbeat, so it passed even with the NOTIFY signal
  removed, because the heartbeat re-read found the notification anyway. It
  now uses a 10 s heartbeat and must deliver within 1 s.
- **Line that did nothing.** One mutation survived because the line it
  changed did nothing: Go's HTTP server already clears the read deadline
  while a handler runs. That line was deleted.
