# Changelog

Newest first. Releases: [GitHub releases](https://github.com/nandini7486/fincore/releases).
Check counts below are as of each phase; they are history, not current totals.

- **Phase 13c: free deployment** ([ADR 0019](decisions/0019-free-deployment.md), [DEPLOY.md](DEPLOY.md)).
  - **Target:** one Oracle Cloud Always Free Ampere VM (2 OCPU / 12 GB as of
    mid-2026), the same Compose file plus `devops/deploy/docker-compose.prod.yml`.
  - **Caddy** is the only public service: Let's Encrypt (or a free
    `sslip.io` name), http → https, HSTS, no `Server` header, 64 KB bodies.
    Grafana, Mailpit and Prometheus stay on the server's loopback (SSH
    tunnel).
  - **Client address through two proxies:** nginx believes `X-Real-IP` only
    from Caddy's fixed address; a forged header is overwritten.
  - **Secrets:** every password, the JWT key and the domain are required;
    `setup.sh` generates them once into a mode-600 file.
  - **Backups:** nightly `pg_dump`, last 7 kept; restore tested.
  - **Fix found on the way:** Docker could give an ordinary container a
    fixed proxy address (.10 or .20) once enough containers ran. Automatic
    addresses now come from the upper half of the subnet.
  - `deploy-check.sh` (30 checks) runs it all locally, in the gate and CI.
- **Phase 13b: NATS JetStream and live scoring** ([ADR 0018](decisions/0018-nats-jetstream.md)).
  - **Publishing:** payments and top-ups go to the `FINCORE_EVENTS` stream
    through a second outbox table (`stream_messages`): queued in the outbox
    transaction, published outside it under a 30 s lease, `Nats-Msg-Id` =
    event ID (10-minute duplicate window), retried until published. NATS
    down: payments still succeed and events wait in the database.
  - **Live scoring:** the AI service reads payments through its durable
    consumer, re-reads each from the database (a message that does not
    match is refused), and checks it against the sender's last 30 days with
    the anomaly rules. Flags: `GET /v1/analytics/live` (admin), logs,
    metrics. Redeliveries are not rescored.
  - **Security:** two NATS accounts. The AI user can only fetch and
    acknowledge its own consumer; the worker can only publish and create the
    stream and that consumer. Testing found that with one account the AI
    user could make NATS write into the stream through a pull request's
    reply subject; accounts close that.
  - **Monitoring:** `FinCoreStreamLagging`, `FinCoreLiveScoringDown`,
    `FinCoreLiveScoringBehind`, runbook entries, a Grafana row.
  - **Database:** migration 19. `fincore_app` cannot change what is
    published or delete it; the AI role cannot read it.
- **Phase 13a: email** ([ADR 0017](decisions/0017-email.md)).
  - **Receipts:** payment sent, payment received and money added, to each
    party, with the amount, the other party's name, the payment ID and the
    time in IST. No balances. `PUT /api/v1/me/preferences` turns them off.
  - **Security emails, always sent:** signed out everywhere (a reused
    refresh token), password changed, webhook added, webhook secret
    changed. Written to the outbox in the transaction that makes the change.
  - **Sending:** queued by an outbox handler (`UNIQUE (event_id, kind)`),
    sent outside any transaction under a 60 s lease, temporary failures
    retried with backoff for 24 h, `5xx` refusals failed at once. STARTTLS
    required unless `SMTP_TLS=none`; a 30 s deadline per conversation.
  - **Header injection:** no user text in headers; recipients must be plain
    addresses (others are stored as failed and never sent); names lose line
    breaks, control characters and direction overrides; every line break
    becomes CRLF before SMTP (no smuggling).
  - **Local:** Mailpit in Compose (hardened, version check off, DNS
    rebinding blocked). A dashboard switch for receipts.
  - **Monitoring:** `FinCoreEmailsStuck`, `FinCoreEmailErrorsHigh`, runbook
    entries, a Grafana "Email" row.
  - **Database:** migration 18. `fincore_app` cannot change a queued
    email's address, subject or body, or delete one; the AI role cannot
    read them.
- **Phase 12b: operating webhooks** ([ADR 0016 amendment](decisions/0016-webhooks.md#amendment-phase-12b-operating-webhooks)).
  - **Delivery log:** `GET /webhooks/{id}/deliveries`, keyset-paged like
    payment history. Removed endpoints keep their log; others get `404`.
  - **Resend:** a `failed` delivery goes back in the queue with the same
    `id` and body and a fresh 24 h window (`window_start`). Audited.
  - **Secret rotation:** a new secret, shown once; the old one keeps
    signing for 24 h (`v1=<new>,v1=<old>`). The endpoint row is locked, so
    concurrent rotations cannot lose a secret. Audited without secrets.
  - **Alerts:** `FinCoreWebhooksStuck` (deliveries overdue by 2 minutes:
    senders not running, critical) and `FinCoreWebhookErrorsHigh` (most
    attempts failing with real traffic, warning). Runbook entries and a
    Grafana "Webhooks" row.
  - **Dashboard:** a Webhooks panel to add, remove and rotate, read
    deliveries and resend failed ones.
  - **Database:** migration 17. `fincore_app` may now update `secret`
    (rotation only) and `window_start`; check constraints keep the
    previous secret and its expiry together.
- **Phase 12a: webhooks** ([ADR 0016](decisions/0016-webhooks.md)).
  - **API:** register, list and remove up to 5 endpoints. The secret is
    shown once. Removal is audited and owner-scoped (`404` for others).
  - **Worker:** fans out each money event, in the outbox transaction,
    to the sender (debit) and the receiver (credit). Messages are built
    per recipient and never include balances or names. Sending happens
    outside any transaction under a 60 s lease; 4 senders by default.
  - **Signing:** HMAC-SHA256 over `t.body` (replay-proof). The same `id`
    and body on every retry.
  - **Retries:** backoff from 30 s, capped at 1 h, for 24 h; then
    `failed`.
  - **SSRF:** `https` and public hosts only. The address is checked again
    at connect time after DNS (rebinding), and covers loopback, private,
    link-local/metadata, CGNAT, NAT64 and 6to4 ranges and IPv4-mapped
    addresses. No redirects and no environment proxy.
    `WEBHOOK_DEV_HOSTS` names local receivers exactly.
  - **Database:** migration 16. `fincore_app` cannot change a URL, secret
    or body, or delete rows; the AI role cannot read either table.
  - **Bug found by a test before release:** the 5-endpoint limit let 12 of
    12 racing requests through. Locking the user and counting in one
    statement takes the count's snapshot before the lock wait. Fixed by
    locking first.
- **Phase 11d: VAPT.** A full assessment of the running stack
  ([report](security/vapt-2026-12.md)). Six findings were fixed; each has a
  check that failed on the code before the fix.
  - **nginx:**
    - no Host-header redirect
    - slowloris cut-off at 10 s
    - 100 connections per address
    - JSON error pages
    - `Permissions-Policy` and COOP
  - **API:** JSON bodies only (`415` otherwise); a CSP on every answer.
  - **AI service:** no-store, nosniff and a CSP; no `server` banner.
  - **Containers:** read-only root, no capabilities, `no-new-privileges`.
- **Phase 11c: sign-in and sign-out gaps.** Each was reproduced by a test
  before it was fixed (ADR 0007 amendment, ADR 0015).
  - **Server:**
    - Sign-out ends the session's access tokens at once: tokens carry `sid`,
      checked on every request, in the AI service too.
    - Sessions end 30 days after sign-in, however often they are refreshed.
    - A lost refresh answer no longer ends every session (30 s retry window,
      with theft still detected).
    - Sign-out cannot be outrun by a concurrent refresh.
    - Migration 15.
  - **Dashboard:**
    - A refresh or request in flight at sign-out cannot sign the tab back
      in, or act as the next user.
    - A duplicated tab asks to sign in instead of spending the original's
      token.
    - A network failure on reload offers a retry.
    - A failed "sign out everywhere" says so.
  - **Tests:**
    - Go: 14 new tests.
    - AI: 4 new tests.
    - Frontend: 17 new tests, 68 in total.
    - Playwright: 5 new browser tests, 10 in total.
    - Mutations: 14 of 14 caught.
- **Phase 11b: the dashboard.** React + TypeScript app, served by non-root
  nginx with a strict CSP. Phase 11 complete.
  - **Screens:** sign in, balances, send money, history, live notifications,
    admin top-up, sign out (everywhere).
  - **Payments:** amounts as strings with the API's rules, and one
    Idempotency-Key per payment across retries.
  - **Sessions and live updates:** single-flight token refresh, and the stream
    read with `fetch` (token in a header, not the URL).
  - **Behind the proxy:** the API now believes `X-Real-IP` only from
    `TRUSTED_PROXIES`, so per-IP limits and the audit log see real clients.
  - **Testing:** `web-check.sh` runs two Playwright browsers on the real
    stack, also in CI.
  - ADR 0015.
- **Phase 11a: live notifications.**
  - `GET /api/v1/notifications/stream` (Server-Sent Events), woken by
    PostgreSQL LISTEN/NOTIFY.
  - Delivery is at least once, resumes from `Last-Event-ID`, and re-checks
    the token on every heartbeat.
  - Streams are bounded per user and per instance, and end on shutdown.
  - `GET /api/v1/accounts` lists your accounts.
  - ADR 0014.
- **Phase 10d: one money path.**
  - `payments.Idempotent` owns the idempotent transaction; the HTTP layer
    only supplies the response format.
  - The synthetic generator decides payments with `payments.Check`, the
    same rule function as live payments, so no copy of the rules remains.
- **Phase 10c: the reviews' remaining findings.**
  - **Login:** a per-IP attempt limit runs before password hashing.
  - **Migration 14:** account-type trigger, complete idempotency responses, no
    `PROCESSING`, no temporary tables.
  - **API:** `no-store` and `nosniff` headers, a safe panic handler, and logout
    `503` when login is not configured.
  - **Code:** password change moved into `auth`, and FAILED payments returned as
    values.
  - **AI and generator:** a simpler generator; parameter parsing and evaluation
    split out.
  - **Docs and ops:**
    - shorter ADRs, archived blueprint and schema notes
    - shared script helpers and a separate worker database login
    - backup, restore and retention notes
    - CI actions pinned by SHA
- **Phase 10b: review fixes.** Four independent reviews; each flaw was
  proven by a failing test before it was fixed.
  - **Auth:**
    - A refresh racing logout-all or a password change could keep a session alive.
    - Repeated logouts wrote unbounded audit rows.
    - IPv6 clients got a failure bucket per address instead of per /64.
  - **Money path:**
    - One handler error with a split multi-byte character or a NUL byte blocked
      the whole outbox queue.
    - Upper-case account IDs were refused.
    - The ₹1 crore limit was enforced only at the HTTP layer; it is now also in
      `payments` and a database `CHECK`.
  - **Database:**
    - `fincore_app` can now update only the columns the code updates (migration 13).
    - Reconciliation checks that success events match successful payments.
  - **AI:**
    - The odd-hour feature hid every night payment after the first.
    - Burst labels sometimes named a known payee as new.
    - The generator never produced ordinary night payments, which flattered the
      model; the honest precision is about 0.70, not 0.75.
    - The anomaly endpoint now runs one ranking at a time and holds no
      connection while scoring.
    - Token subjects must be user IDs.
  - **CI:**
    - Database tests fail instead of skipping if the URL is lost.
    - `gate.sh` could pass with failing Python tests.
    - Log checks passed vacuously on missing logs.
- **Phase 10: anomaly detection.** An Isolation Forest ranking with rule-based
  reasons, scored against ground truth
  ([ADR 0013](decisions/0013-anomaly-detection.md)).
- **Phase 9b: synthetic history and account profiles.** A seeded generator
  (`fincorectl seed synthetic`) and `GET /v1/analytics/accounts/{id}`
  ([ADR 0012](decisions/0012-synthetic-payment-history.md)).
- **Phase 9a — read-only AI service:** `ai-service/` (Python 3.13, FastAPI,
  uv): failure analysis; tokens verified with the public key only, with
  immediate revocation across services; migration 12 gives `fincore_ai` SELECT
  on three minimal views and nothing else; image, `ai` Compose profile,
  Prometheus DNS discovery, `FinCoreAIServiceDown`; 97 Python tests,
  `ai-check.sh` (26 checks) in CI and the gate
  ([ADR 0011](decisions/0011-ai-service-read-only.md)).

- **Phase 8b — SLOs:** availability (99.9% not 5xx) and latency (99% within
  100 ms) SLOs generated from one definition, with multi-window multi-burn-rate
  alerts (page and ticket, every burn pair tested in isolation), an SLO
  dashboard, and `loadtest.sh MONITORING=1`, which checks Prometheus against k6
  (exact request count, p99, no false alarms). Fixed: **4 checks that could not
  fail** (`! … | grep -q` under `pipefail`), including compose-check's
  "no token in logs" since 6a; Grafana **downloaded plugins from the internet** at
  startup despite "nothing leaves the machine"; the gate now names a missing
  test database instead of failing 100+ tests
  ([ADR 0010](decisions/0010-slos-and-burn-rate-alerts.md)). Phase 8 complete.

- **Phase 8a — monitoring and alerts:** Prometheus v3.16.0, Alertmanager
  v0.35.1 and Grafana 13.3.2 under a `monitoring` Compose profile; the worker
  reconciles every 5 min and exports the result; 13 alerts with promtool unit
  tests (generated, coverage- and runbook-checked) and inhibition; a generated
  23-panel dashboard; `RUNBOOK.md`; `monitoring-lint.sh` and
  `monitoring-check.sh` (real alerts driven end to end) in CI and the gate.
  Load-test results no longer overwrite earlier runs
  ([ADR 0009](decisions/0009-monitoring-and-alerting.md)).

- **Phase 7c — login abuse protection:** per-account throttling (reserve and
  refund, exact under concurrency, no success signal while throttled, no
  existence oracle); `POST /api/v1/me/password` with a concurrent-change
  guard; NIST-style policy with NFKC normalization, blocklist, patterns and
  user context. Fixed: NUL in the login email returned `500`, and **NUL in a
  request let it escape the audit log** (since Phase 2). Smoke 56 checks,
  compose-check 50 ([ADR 0008](decisions/0008-login-abuse-protection.md)).
  Phase 7 complete.

- **Phase 7b — password login + JWT:** migration 11 (`password_hash`,
  `auth_version`, `refresh_tokens`); argon2id with bounded concurrency and
  tamper-proof parsing; Ed25519 JWT access tokens (algorithm pinned twice);
  rotating single-use refresh tokens where reuse ends every session;
  immediate revocation through `auth_version`; login/refresh/logout/logout-all;
  `fincorectl user set-password` (stdin) and `jwt-key generate`; worker cleans
  up old refresh tokens. Smoke 50 checks, compose-check 48
  ([ADR 0007](decisions/0007-password-login-and-jwt.md)).

- **Phase 7a — rate limiting:** bounded in-memory token buckets for auth
  failures per IP (refused unaudited beyond the limit, closing the V1
  audit-log limitation), requests per user and money writes per user; `429` +
  `Retry-After`; `fincore_rate_limited_total`; `RATE_LIMIT_*` settings;
  `compose-check.sh` 44 checks ([ADR 0006](decisions/0006-rate-limiting.md)).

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
  metrics; the [performance baseline](performance/README.md) with raw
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
  ([ADR 0004](decisions/0004-transactional-outbox-and-worker.md)).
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
  audited ([ADR 0003](decisions/0003-idempotency-claim-inside-the-transaction.md)).
  A deterministic in-flight duplicate test catches a naive check-then-insert
  10/10 times.
- **Phase 2d — reading payments:** `GET /api/v1/payments/{id}` (sender or
  receiver owner) and `GET /api/v1/accounts/{id}/payments` with keyset
  pagination and an opaque cursor ([ADR 0002](decisions/0002-keyset-pagination-for-history.md));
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
  accounts ([ADR 0001](decisions/0001-not-found-for-inaccessible-accounts.md));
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
