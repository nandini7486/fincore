# 0019: A free hosted deployment

- **Status:** Accepted
- **Date:** 2026-12-04
- **Phase:** 13c (deployment)

## Context

FinCore runs as nine containers locally:

- Postgres
- the Go API and worker
- NATS
- Mailpit
- the AI service (scikit-learn)
- the dashboard
- the monitoring stack

The goal is to put it on the internet at no cost, without weakening what
the local setup guarantees.

Free options checked in December 2026:

| Option | Fit |
|---|---|
| Oracle Cloud Always Free, Ampere A1 | 2 OCPU / 12 GB RAM (halved in June 2026), 200 GB disk, 10 TB traffic. Runs the whole Compose stack. Arm. |
| Google Cloud e2-micro | 1 GB RAM: not enough for Postgres + AI service + monitoring. |
| Render / Koyeb / similar | One web service each, sleep when idle, short-lived free databases: the worker, NATS and Postgres do not fit. |

## Decision

1. **One Oracle Always Free Arm VM** (Ubuntu 24.04, 2 OCPU, 12 GB)
   running the same Compose file as local development, plus an override
   (`devops/deploy/docker-compose.prod.yml`). One configuration, tested
   locally; no second way to run the system.
2. **Caddy is the only public entry.**
   - It listens on 80 and 443, gets and renews Let's Encrypt
     certificates by itself, and redirects http.
   - It sends HSTS, removes the `Server` header, caps request bodies at
     64 KB, and proxies to the dashboard's nginx, which proxies `/api`.
   - Its admin API is off.
   - Everything else binds to 127.0.0.1 or stays on Docker's network.
     Grafana and Mailpit are reached through an SSH tunnel.
3. **The client address survives two proxies.**
   - Caddy, at a fixed address, replaces `X-Real-IP` with the connecting
     address. nginx believes that header only from Caddy's address; the
     API believes it only from nginx's (ADR 0006).
   - A forged header from the internet is overwritten at the first hop.
     Rate limits and the audit log see the real client.
4. **No default secret in production.** The override requires every
   database and NATS password, the Grafana password, the JWT key and the
   domain (`${VAR:?}`), so Compose stops before starting anything if one is
   missing. `setup.sh` generates them once with `openssl rand`, into a
   mode-600 file that is never printed or committed.
5. **Name without buying a domain:** `<ip-with-dashes>.sslip.io` resolves
   to the server, so Let's Encrypt can issue for it. A real domain works
   the same way.
6. **Backups:** a nightly `pg_dump` (compressed, mode 600, last 7 kept).
   The check restores one and compares the ledger.
7. **Arm:**
   - Images are built on the server.
   - The Go binaries are pure Go.
   - Every base image and every compiled Python wheel exists for arm64.
     The check verifies this, since this machine cannot run Arm.

## Tested

`devops/scripts/deploy-check.sh` starts the production configuration
locally, with Caddy's local CA in place of Let's Encrypt. It checks:

- missing secrets are refused;
- the exposure is right;
- TLS and the redirect work;
- the headers and the body limit are in place;
- the client address survives the proxies and forgery is ignored;
- payments, SSE, NATS live scoring and email all work through it;
- tokens stay out of Caddy's log;
- backup and restore work;
- the images exist for arm64.

## Trade-offs

- **One VM is a single point of failure.** No replicas, and backups live
  on the same disk until copied off. This is fine for a demonstration,
  not for real money.
- **Free tier terms change, and Oracle may reclaim idle VMs.**
  `docs/DEPLOY.md` says so and links the official page.
- **Email still goes to Mailpit.** Real delivery needs a paid relay and a
  verified domain (ADR 0017).
- **Updates rebuild on the server** (`git pull && setup.sh`), with a few
  seconds of downtime. A registry and CI-built Arm images would make this
  faster. They are not needed at this size.
- **Monitoring alerts are evaluated but not sent anywhere.** Alertmanager
  has no receiver configured; adding email or chat is a one-line change
  once there is somewhere to send them.
