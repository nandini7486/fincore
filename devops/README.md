# FinCore — DevOps

Everything needed to run and operate FinCore locally.

| Path | Purpose |
|---|---|
| `docker-compose.yml` | Local stack: PostgreSQL, migrate, API, worker, fincorectl; opt-in `web`, `monitoring` and `ai` profiles. A fixed network (172.30.57.0/24) gives the dashboard proxy a known address to trust |
| `.env.example` | Template for `devops/.env` (git-ignored) |
| `docker/Dockerfile` | One distroless, non-root image with all four Go binaries |
| `docker/postgres-init/` | First-boot script: the least-privilege database logins |
| `monitoring/` | Prometheus, Alertmanager, Grafana: rules, tests, dashboards, runbook ([README](monitoring/README.md)) |
| `scripts/gate.sh` | The phase gate: everything CI runs, in order ([TESTING](../docs/TESTING.md)) |
| `scripts/smoke.sh` | Real binaries over HTTP on a fresh database |
| `scripts/compose-check.sh`, `ai-check.sh`, `monitoring-check.sh`, `web-check.sh` | The Compose stack checked as an operator would; shared helpers in `scripts/lib.sh` |
| `docker/nats/nats.conf` | NATS: two accounts, the worker and the AI service each allowed only their part (ADR 0018) |
| `deploy/` | The hosted deployment (ADR 0019): production override, Caddyfile, `setup.sh`, `backup.sh`. How-to: [docs/DEPLOY.md](../docs/DEPLOY.md) |
| `scripts/deploy-check.sh` | The production configuration run locally (Caddy with a local CA) |
| `scripts/monitoring-lint.sh` | Static monitoring checks (generated files, promtool, amtool) |
| `scripts/loadtest.sh` | k6 load test and its report ([results](../docs/performance/README.md)) |

CI lives in [`/.github/workflows`](../.github/workflows) at the repository root,
because GitHub only reads workflows from there.

## Run everything

From the repository root:

```sh
cp devops/.env.example devops/.env      # optional: every value has a default
docker compose -f devops/docker-compose.yml up -d --build --wait
docker compose -f devops/docker-compose.yml ps
```

Start order is enforced by Compose:

```
postgres (healthy) ──► migrate (runs once, exit 0 required) ──► api + worker
```

If a migration fails, the API and worker never start against a half-migrated
schema.

> **Older volume?** The database logins are created only when the volume is
> first initialised. If the worker cannot log in as `fincore_worker`, recreate
> the volume with `docker compose -f devops/docker-compose.yml down -v`
> (deletes local data), or create the login by hand as in
> `docker/postgres-init/01-app-login-role.sh`.

| Service | Port (127.0.0.1 only) | Database login |
|---|---|---|
| `api` | `8080` API, `9090` `/metrics` | `fincore_api` (member of `fincore_app`) |
| `worker` | `9091` `/metrics` | `fincore_worker` (member of `fincore_app`) |
| `ai` (profile `ai`) | `8090` API, `9094` `/metrics` | `fincore_ai_login` (member of `fincore_ai`, read-only) |
| `web` (profile `web`) | `8081` dashboard; proxies `/api` | none (nginx, non-root; the API trusts its `X-Real-IP` via `TRUSTED_PROXIES`) |
| `migrate` | — (exits) | `fincore` (schema owner) |
| `postgres` | `5432` | — |

Create users and check the books with the admin CLI:

```sh
docker compose -f devops/docker-compose.yml run --rm fincorectl user create -name Alice -email alice@example.com
docker compose -f devops/docker-compose.yml run --rm fincorectl reconcile
```

## The image

`docker/Dockerfile` builds all four binaries (`api`, `worker`, `migrate`,
`fincorectl`) as static Go binaries and copies them into
`gcr.io/distroless/static-debian12:nonroot`. The image has no shell or
package manager, runs as uid 65532 and is about 70 MB on disk.
Because there is no `curl`, the container healthcheck is the binary itself:
`/app/api healthcheck` (asks `/readyz`), or `/app/api healthcheck <url>`
(used for the worker's metrics port).

```sh
docker build -f devops/docker/Dockerfile --build-arg VERSION=v1.0.0 -t fincore:v1.0.0 .
```

## Least-privilege database login

The API and worker never connect as the schema owner. On the volume's first
start, `docker/postgres-init/01-app-login-role.sh` creates two logins with no
privileges of their own, `fincore_api` (API and fincorectl) and
`fincore_worker`, both members of `fincore_app`, whose grants come from the
migrations. So the running application **cannot** `DELETE` or `UPDATE` ledger
entries or audit records, or change the schema.

The worker has its own login so its sessions show up as its own in
`pg_stat_activity`, and it can be given its own connection limit or password
rotation without touching the API. `compose-check.sh` verifies all of this,
including that the worker really connects as `fincore_worker`, is not a
superuser and owns nothing.

## Metrics

`/metrics` (Prometheus text format) is served on a separate internal port,
never on the public API port. Main series:

| Metric | What it tells you |
|---|---|
| `fincore_http_requests_total{method,route,status}` | Traffic and error rate per route. `route` is the route *pattern*, so random URLs cannot create new series |
| `fincore_http_request_duration_seconds{method,route}` | Latency histogram (p50/p95/p99 via `histogram_quantile`) |
| `fincore_http_requests_in_flight` | Concurrent requests |
| `fincore_db_pool_*` | Connections in use, and how often and how long requests waited for one |
| `fincore_outbox_pending_events`, `fincore_outbox_oldest_pending_age_seconds` | Worker backlog and lag (read from the database at scrape time) |
| `fincore_outbox_failing_events`, `fincore_outbox_events_handled_total{event_type,result}` | Delivery failures |
| `fincore_build_info{version,component}` | Which build is running |

Route label meanings: a `401` carries the route it was aimed at (so token
guessing against `/api/v1/payments` shows up there); `/api/v1/*` is an
unknown path under `/api/v1`; `unmatched` is no route at all (unknown path
or `405`).

## Check the deployment

```sh
devops/scripts/compose-check.sh
```

Builds the image, starts its own Compose project on separate ports, checks
containers, database privileges, the API, metrics, rate limiting, reconcile,
graceful stop and restart, and stopping PostgreSQL under the running stack,
then deletes everything on exit. CI runs it on every push.

## Backups and restore

What must be backed up:

| What | Why | How |
|---|---|---|
| The PostgreSQL database | Every balance, ledger entry, payment and audit record | `pg_dump` (below) |
| `JWT_SIGNING_KEY` | Without it every issued access token stops verifying, and the AI service's `JWT_PUBLIC_KEY` must be re-derived | A secrets manager, never next to the dump |
| Database login passwords (`.env` values) | The restored database still expects them | The same secrets manager |

Prometheus and Grafana data are rebuildable and not backed up; dashboards and
rules are in git.

Back up the Compose database (a consistent snapshot, the server keeps running):

```sh
docker compose -f devops/docker-compose.yml exec -T postgres \
  pg_dump -U fincore -d fincore -Fc > fincore-$(date -u +%Y%m%dT%H%M%SZ).dump
```

Restore into a fresh volume (roles are cluster-wide and not in the dump; the
init script recreates them on first start):

```sh
docker compose -f devops/docker-compose.yml down -v
docker compose -f devops/docker-compose.yml up -d --wait postgres
docker compose -f devops/docker-compose.yml exec -T postgres \
  pg_restore -U fincore -d fincore --clean --if-exists --exit-on-error < fincore-<stamp>.dump
docker compose -f devops/docker-compose.yml up -d --wait     # migrate is a no-op, then api + worker
docker compose -f devops/docker-compose.yml run --rm fincorectl reconcile
```

**Restore drill** (do it before you need it): restore the latest dump into a
scratch Compose project (`COMPOSE_PROJECT_NAME=fincore-drill` with other
ports), then check that `fincorectl reconcile` prints `OK`, `migrate status`
shows no pending migrations, a known account's balance and its latest
payments match production, and a login with a known user works with the
backed-up `JWT_SIGNING_KEY`. A backup that has never been restored is not a
backup.

## Data retention and PII

`audit_log` is append-only by design (a trigger rejects `UPDATE`, `DELETE`
and `TRUNCATE`), so it keeps client IP addresses and user IDs, which link to
names and emails in `users`, forever. That is the point of an audit trail,
and fine for a simulation. A real deployment would need a stated policy:

- **Keep** audit records for the regulatory period (for Indian payment
  systems, several years), then archive them to write-once storage and drop
  whole monthly partitions, rather than deleting rows.
- **Minimise** what is stored: truncate IP addresses (e.g. a /24 or /64) after
  a short window if fraud work does not need them.
- **Erasure requests** are met by pseudonymising the `users` row (name, email),
  not by editing the audit log; the audit record keeps the user ID only.
- Dumps contain the same personal data: encrypt them and expire them on the
  same schedule.

## Stop / reset

```sh
docker compose -f devops/docker-compose.yml down        # stop, keep data
docker compose -f devops/docker-compose.yml down -v     # stop and DELETE all data
```
