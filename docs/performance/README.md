# FinCore V1 performance baseline

Measured on 2026-11-29 with k6 against the real Docker Compose stack. Every
number below comes from the raw results in [`results/`](results); nothing is
estimated or rounded up. The blueprint (NFR-04) asks for a measured baseline
*before* setting targets; the targets at the end were set from these runs.

## TL;DR

On one laptop running the load generator, API, worker and PostgreSQL together:

| What | Result |
|---|---|
| Mixed workload, steady 50–440 req/s | **p99 2.7–3.5 ms**, 0 errors |
| Healthy limit (p99 < 20 ms) | **≈ 1,300 req/s** with a 10-connection pool |
| Saturation | ≈ 1,890 req/s (pool 10), ≈ 2,010 req/s (pool 20) |
| Two hot accounts (worst-case lock contention) | healthy to ≈ 600 transfers/s, ceiling ≈ 815/s (≈ 410/s per account) |
| Notification worker (one process) | ≈ 925–1,030 events/s |
| Correctness under every load | **0 unexpected responses** in 5 runs (739,578 requests); duplicates charged once; books reconcile after every run |

The system never returned an error, even when saturated: it slowed down
instead. The limits found are **CPU on a shared laptop, then pool size, then
per-account row locks**, in that order, and are explained below.

## Environment

| | |
|---|---|
| Machine | Laptop, Intel Core i7-1185G7 (4 cores / 8 threads), 14 GiB RAM, Linux 6.17 |
| Stack | `devops/docker-compose.yml`: PostgreSQL 16.16 (**default configuration**), API, one worker, all in Docker 29.7 |
| API | `DB_MAX_CONNS=10` unless stated; image built from commit `6bbfa7a` (the application code in this release; this PR changes only build and test tooling) |
| Load generator | k6 v2.4.0 in Docker on the **same machine** (host network) |
| Data | 50 users, 50 accounts, each funded with ₹1,00,00,000.00; tables start empty and grow during each run (up to 94,000 payments and 188,000 ledger entries) |

**Caveat that matters:** k6, the API, the worker and PostgreSQL share 8
threads. At high load k6 itself uses a large share of the CPU, so these numbers
are a floor for what the server can do on dedicated hardware, not a ceiling.

## Method

`devops/scripts/loadtest.sh <profile>` starts a fresh Compose stack, creates
users with `fincorectl`, runs [`loadtest.js`](../../devops/scripts/loadtest.js),
samples pool, lock and outbox metrics every 2 s, waits for the worker to drain,
then runs `fincorectl reconcile`. `loadtest_report.py` writes each run's
`report.md` and a 10-second `timeline.csv`.

Workload mix (steady and ramp): **40%** transfers between random users,
**10%** a transfer plus a retry with the same `Idempotency-Key` (the replay
must return the same payment with `Idempotent-Replayed: true`), **50%** reads
(account 20%, history 20%, notifications 10%). Every response's status is
checked. A wrong status fails the run.

| Profile | Load | Purpose |
|---|---|---|
| `steady` | 50, 100, 200, 400 iterations/s, 60 s each | Latency at realistic rates |
| `ramp` | 100 → 2,000 iterations/s over 180 s | Find the knee and the saturation point |
| `hot` | 100 → 1,500 transfers/s over 120 s, each touching one of **2** accounts | Worst-case row-lock contention |

## Results

### Steady ([results](results/2026-11-29-steady-pool10/report.md))

| Stage | Achieved req/s | p50 ms | p95 ms | p99 ms | Transfer p99 ms | Read p99 ms | Failed |
|---|---|---|---|---|---|---|---|
| 50/s | 55 | 1.01 | 2.60 | 3.54 | 3.93 | 1.36 | 0 |
| 100/s | 110 | 0.82 | 2.25 | 2.81 | 3.10 | 1.11 | 0 |
| 200/s | 221 | 0.65 | 2.02 | 2.74 | 3.03 | 1.01 | 0 |
| 400/s | 440 | 0.72 | 2.12 | 2.81 | 3.21 | 1.10 | 0 |

22,620 payments, each with two ledger entries and one notification; outbox
lag never above 0.9 s; 4 pool waits in the whole run; reconcile clean. A
second steady run earlier the same day gave p99 3.43 / 2.82 / 2.53 / 3.74 ms.
Latency at 50/s being slightly *higher* than at 200/s is consistent with CPU
frequency scaling on an idle laptop; it was seen in both runs.

### Ramp: where it bends

p99 per 10-second bucket against the load reached in that bucket (pool 10 is
run 2):

```mermaid
xychart-beta
    title "p99 latency (ms) as load ramps up"
    x-axis "achieved req/s (approx.)" [165, 274, 391, 509, 624, 745, 860, 973, 1094, 1210, 1317, 1438, 1554, 1654, 1760, 1805, 1891]
    y-axis "p99 ms" 0 --> 600
    line [3.2, 3.1, 2.9, 3.0, 3.1, 3.8, 5.0, 9.6, 6.6, 9.6, 8.9, 50.2, 58.7, 133.4, 229.1, 351.6, 594.7]
    line [3.2, 3.0, 2.9, 3.1, 3.0, 3.4, 4.0, 35.0, 8.0, 6.2, 14.0, 12.8, 29.6, 124.9, 60.1, 193.8, 163.9]
```

*Upper line: pool 10. Lower line: pool 20.* Full timelines:
[pool 10 run 1](results/2026-11-29-ramp-pool10-run1/timeline.csv),
[pool 10 run 2](results/2026-11-29-ramp-pool10-run2/timeline.csv),
[pool 20](results/2026-11-29-ramp-pool20/timeline.csv).

| | Pool 10 (run 2) | Pool 20 |
|---|---|---|
| p99 < 10 ms up to | ≈ 1,320 req/s | ≈ 1,210 req/s (one 35 ms bucket at 975) |
| p99 at ≈ 1,440 req/s | 50 ms | 12.8 ms |
| p99 at ≈ 1,555 req/s | 59 ms | 30 ms |
| Peak throughput | ≈ 1,890 req/s | ≈ 2,010 req/s |
| p99 at peak | ≈ 830 ms | ≈ 400 ms |
| Requests that waited for a connection | 175,704 | 121,539 |
| Failed requests | 0 | 0 |

**Why it bends.** Two limits, measured, not assumed:

1. **Pool size.** With 10 connections, requests start waiting for a free
   connection at about 1,400 req/s (the pool's wait counter climbs from a few
   hundred to thousands), and the pool is often completely in use from about
   1,550 req/s. Doubling the pool halves p99 near the knee.
2. **CPU.** Doubling the pool raised peak throughput only about 6%. Sampling
   `pg_stat_activity` at saturation shows only 2–4 backends actually working
   at any instant; the rest wait in `ClientRead`, i.e. PostgreSQL is waiting
   for the API to send its next statement. The database is not the bottleneck;
   the shared CPU (k6 + API + worker + PostgreSQL) is.

**An unexplained stall (run 1).** In the first pool-10 ramp, one 10-second
bucket at only ≈ 600 req/s had p99 1.2 s: for 1–2 seconds every connection
was held at once (132 requests in flight, 1 lock waiter), then it recovered
fully. It did **not** reproduce in run 2 or in the pool-20 run, and no
PostgreSQL checkpoint or error was logged in the reproduction. The most likely
cause is a host-level I/O stall (every commit waits for a WAL flush), but this
is not proven. The run's data is kept as-is in
[`ramp-pool10-run1`](results/2026-11-29-ramp-pool10-run1/timeline.csv).
Later runs also record PostgreSQL wait events, so a repeat would show its cause.

### Hot accounts ([results](results/2026-11-29-hot-pool10/report.md))

Every transfer sends to, or receives from, one of two accounts, so all of them
serialise on two row locks.

| Offered (transfers/s) | Achieved | p50 ms | p99 ms |
|---|---|---|---|
| ≈ 150–500 | same | 1.4–1.7 | 3.2–4.4 |
| ≈ 615 | 616 | 2.1 | 14.9 |
| ≈ 730 | 730 | 3.1 | 79.6 |
| ≥ 850 | **≈ 815 (ceiling)** | ≈ 1,200 | ≈ 1,400 |

- **Per-account ceiling ≈ 410 transfers/s.** Each hot row can be locked by
  one transaction at a time, so a transfer holds its lock for about 2.4 ms
  (1 s ÷ 410), covering:
  payment row, two balance updates, two ledger entries, the audit record, the
  outbox event, the idempotency record and the commit's WAL flush.
- **No errors, no deadlocks, no 503s.** Lock order by account ID keeps
  opposite transfers from deadlocking; 76,244 checks passed and the books
  reconciled. Saturated latency (≈ 1.2 s) is bounded here by k6's cap of 1,000
  concurrent virtual users. With more concurrent clients, waits would exceed
  the 2 s `lock_timeout` and the API would answer `503` + `Retry-After` as
  designed, instead of queueing forever.

### Notification worker

The outbox backlog peaked at 25,000–30,500 events at the end of the ramp and
hot runs (lag up to 30–45 s), then one worker drained it at **≈ 925–1,030
events/s** (from `samples.csv`). Under peak load the API created payments
faster than one worker, sharing the same CPU, could deliver them. Payments are
never delayed by this, because delivery is asynchronous by design; only
notifications arrive late. Running more workers is already supported and
tested (`FOR UPDATE SKIP LOCKED`); measuring how far that scales is listed below.

## Targets set from this baseline

Correctness, on every run: **0 unexpected responses and a clean reconcile**
(enforced by `loadtest.js` thresholds and `loadtest.sh`).

Latency, on the reference laptop above, pool 10:

| Load | Target | Measured | Enforced |
|---|---|---|---|
| Steady 50–400 iterations/s | p99 < 10 ms per stage | 2.7–3.7 ms | Yes: `steady` fails above it |
| Up to 1,000 req/s mixed | p99 < 25 ms | ≤ 9.6 ms (run 2); one 35 ms bucket with pool 20; run 1's one-off stall (above) broke it | Reported, not enforced (ramp) |

Different hardware gives different numbers. Re-run `steady` and compare
against the same machine, not against this table.

## What would raise the limits (V2, not done)

Ordered by what the data points at:

1. Run the load generator on a separate machine, so the server gets all the CPU.
2. Size `DB_MAX_CONNS` to the CPU (20 helped near the knee here).
3. Scale workers horizontally and measure delivery throughput with 2–4 workers.
4. Tune PostgreSQL (`shared_buffers`, WAL settings) from its defaults, and
   consider `synchronous_commit` trade-offs only with a documented durability
   decision.
5. For hot accounts: the per-row ceiling is inherent to strict per-account
   ordering; real systems shard hot merchant accounts or batch their credits.

## Reproduce

```sh
devops/scripts/loadtest.sh steady          # ~5 min, includes the p99 guard
devops/scripts/loadtest.sh ramp            # ~4 min
devops/scripts/loadtest.sh hot             # ~3 min
API_DB_MAX_CONNS=20 devops/scripts/loadtest.sh ramp
```

Requirements: Docker with Compose, `curl`, `jq`, `python3`. Results are written
to `docs/performance/results/<date>-<profile>-pool<N>/`.

## Metrics checked against k6 (Phase 8b)

`MONITORING=1 devops/scripts/loadtest.sh steady` also runs Prometheus and
compares what it recorded with what k6 measured independently
([results](results/2026-11-30-steady-pool10/run.txt)):

| Check | Result |
|---|---|
| Requests counted by the API (`fincore_http_requests_total`) vs sent by k6 | **49,585 = 49,585**, an exact match |
| p99: server-side histogram vs client-side k6 | 2.49 ms vs 2.67 ms (server ≤ client, as it must be: the client adds network time) |
| Alerts fired during healthy load | **0** (no false alarms) |
| SLO budgets after the run | availability 1, latency 1 (untouched) |

The dashboards and SLOs are built on these counters, so the numbers they
show are the numbers that happened.
