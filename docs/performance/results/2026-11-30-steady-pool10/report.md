# Load test run

```
profile:          steady
date:             2026-11-30T11:04:53Z
commit:           41c9ca1 (+ uncommitted changes)
cpu:              11th Gen Intel(R) Core(TM) i7-1185G7 @ 3.00GHz (8 threads)
memory:           14 GiB
os:               Linux 6.17.0-41-generic
docker:           29.7.2
k6:               k6 v2.4.0 (commit/dd9395906d, go1.27.3, linux/amd64)
postgres:         16.16, default config
api pool size:    10 (DB_MAX_CONNS)
rate limits:      per-user 100000/s, money 100000/s (raised for the load test)
users/accounts:   50
load generator:   same machine as the stack (k6 in Docker, host network)

k6 exit code:     0 (non-zero = a threshold failed: correctness, or the steady p99 guard)
payments:         SUCCESS=22415
ledger entries:   44830
notifications:    22415
outbox pending:   0 after drain
max outbox lag:   0.9 s
max lock waiters: 0
pool waits:       8 acquires waited, 0.04806754 s total
reconcile:        yes
monitoring:       MONITORING=1 (Prometheus scraped the run)
  requests:       API counted 49585, k6 sent 49585 (exact match)
  p99:            server-side (histogram) 2.48918208414308 ms, client-side (k6) 2.674229919999997 ms
  alerts fired:   0 during the run
  SLO budget:     availability 1, latency 1 (1 = untouched)
  verdict:        yes
```

## Per stage

Fixed stages last 60 s; `ramp` 180 s and `hot` 120 s (averages over a ramp). *Achieved* counts HTTP requests (a retry iteration sends two).

| Stage | Achieved req/s | p50 ms | p95 ms | p99 ms | max ms | Transfer p99 ms | Read p99 ms | Failed |
|---|---|---|---|---|---|---|---|---|
| r050 | 55 | 1.04 | 2.72 | 5.79 | 25.4 | 14.49 | 1.73 | 0.000% |
| r100 | 110 | 0.80 | 2.29 | 2.73 | 13.6 | 3.09 | 1.16 | 0.000% |
| r200 | 220 | 0.59 | 1.95 | 2.41 | 16.2 | 2.88 | 0.94 | 0.000% |
| r400 | 440 | 0.63 | 1.80 | 2.33 | 27.1 | 2.86 | 1.02 | 0.000% |

## Per endpoint (whole run)

| Endpoint | Requests | p50 ms | p95 ms | p99 ms |
|---|---|---|---|---|
| `GET /accounts/{id}` | 8948 | 0.28 | 0.64 | 0.88 |
| `GET /accounts/{id}/payments` | 9108 | 0.44 | 0.89 | 1.22 |
| `GET /notifications` | 4583 | 0.57 | 0.86 | 1.30 |
| `POST /payments` | 22365 | 1.48 | 2.37 | 3.18 |
| `POST /payments (replay)` | 4481 | 0.45 | 0.70 | 1.00 |
| `http://127.0.0.1:18380/api/v1/accounts` | 50 | 0.60 | 0.94 | 3.31 |
| `http://127.0.0.1:18380/api/v1/accounts/01a4ad03-1267-41b6-93c8-45d3eff33a44/topups` | 1 | 1.56 | 1.56 | 1.56 |
| `http://127.0.0.1:18380/api/v1/accounts/10f2890e-4ead-4fe2-8ff4-d9f18ab7cf95/topups` | 1 | 1.37 | 1.37 | 1.37 |
| `http://127.0.0.1:18380/api/v1/accounts/1e75b5c8-3233-4315-a8b4-a643cce90e1d/topups` | 1 | 1.50 | 1.50 | 1.50 |
| `http://127.0.0.1:18380/api/v1/accounts/1ee304e6-d2e2-417e-842e-40f0f2e68570/topups` | 1 | 1.48 | 1.48 | 1.48 |
| `http://127.0.0.1:18380/api/v1/accounts/218cf0fa-9d48-48d9-b58d-4856c861be89/topups` | 1 | 1.46 | 1.46 | 1.46 |
| `http://127.0.0.1:18380/api/v1/accounts/280f18b8-74e6-4419-9fae-6d0b07b42774/topups` | 1 | 2.26 | 2.26 | 2.26 |
| `http://127.0.0.1:18380/api/v1/accounts/36f8b5a2-c003-49a0-ba7d-5a07aa888403/topups` | 1 | 1.56 | 1.56 | 1.56 |
| `http://127.0.0.1:18380/api/v1/accounts/38526e51-199f-425e-98e1-bfaa92810c82/topups` | 1 | 1.44 | 1.44 | 1.44 |
| `http://127.0.0.1:18380/api/v1/accounts/3ac115c5-d5f1-499b-b0fa-89c45a616418/topups` | 1 | 1.34 | 1.34 | 1.34 |
| `http://127.0.0.1:18380/api/v1/accounts/3b909483-da48-4dd7-96ee-587827d4e8ad/topups` | 1 | 1.45 | 1.45 | 1.45 |
| `http://127.0.0.1:18380/api/v1/accounts/3d6c5d26-b410-4a0f-93e5-557a85bb335d/topups` | 1 | 1.41 | 1.41 | 1.41 |
| `http://127.0.0.1:18380/api/v1/accounts/4235cb4e-2906-4fbf-a82d-8cc936c6562e/topups` | 1 | 1.38 | 1.38 | 1.38 |
| `http://127.0.0.1:18380/api/v1/accounts/4277c1d0-a3d4-4f18-ac2e-524a497ae0ca/topups` | 1 | 1.32 | 1.32 | 1.32 |
| `http://127.0.0.1:18380/api/v1/accounts/5019b31f-6900-429b-9b08-4c5428922fd2/topups` | 1 | 2.71 | 2.71 | 2.71 |
| `http://127.0.0.1:18380/api/v1/accounts/5600c52f-34bb-4f74-a081-f02a99ef1bd9/topups` | 1 | 1.43 | 1.43 | 1.43 |
| `http://127.0.0.1:18380/api/v1/accounts/5f94ac63-0d3b-4a90-8072-f03b9664bddf/topups` | 1 | 1.37 | 1.37 | 1.37 |
| `http://127.0.0.1:18380/api/v1/accounts/621e5c28-64ca-494b-856f-40f8816591ff/topups` | 1 | 1.72 | 1.72 | 1.72 |
| `http://127.0.0.1:18380/api/v1/accounts/6eb2819a-05ea-472c-be03-fff536cfa2aa/topups` | 1 | 1.76 | 1.76 | 1.76 |
| `http://127.0.0.1:18380/api/v1/accounts/7a9ac681-923e-4c64-8429-95184160f382/topups` | 1 | 1.53 | 1.53 | 1.53 |
| `http://127.0.0.1:18380/api/v1/accounts/7fa48b01-d8d8-483d-a961-d0beec837460/topups` | 1 | 1.39 | 1.39 | 1.39 |
| `http://127.0.0.1:18380/api/v1/accounts/83593c86-53be-4169-ba5b-cef4724aaa8c/topups` | 1 | 1.62 | 1.62 | 1.62 |
| `http://127.0.0.1:18380/api/v1/accounts/86fb148d-f08f-40dc-89fa-66bf5ff052ea/topups` | 1 | 1.41 | 1.41 | 1.41 |
| `http://127.0.0.1:18380/api/v1/accounts/8aa30c24-a627-4d8d-bc04-fd1f72f064fc/topups` | 1 | 1.35 | 1.35 | 1.35 |
| `http://127.0.0.1:18380/api/v1/accounts/8c599cda-1d29-4b21-9779-b6ee0c8d2007/topups` | 1 | 1.40 | 1.40 | 1.40 |
| `http://127.0.0.1:18380/api/v1/accounts/912024df-cbdd-4f10-91f5-48b137bab669/topups` | 1 | 1.35 | 1.35 | 1.35 |
| `http://127.0.0.1:18380/api/v1/accounts/950f52c0-d471-4307-b9c2-d25e39f0511b/topups` | 1 | 1.68 | 1.68 | 1.68 |
| `http://127.0.0.1:18380/api/v1/accounts/9aa3fd9c-12d1-4322-8806-7c094996cf74/topups` | 1 | 1.38 | 1.38 | 1.38 |
| `http://127.0.0.1:18380/api/v1/accounts/9e549a86-6726-4345-9651-c8a1835b268b/topups` | 1 | 1.37 | 1.37 | 1.37 |
| `http://127.0.0.1:18380/api/v1/accounts/a29e4ac5-3960-433c-92a3-941662c57c75/topups` | 1 | 1.37 | 1.37 | 1.37 |
| `http://127.0.0.1:18380/api/v1/accounts/b78264b9-5787-48f3-b35e-af9caec92fe6/topups` | 1 | 1.34 | 1.34 | 1.34 |
| `http://127.0.0.1:18380/api/v1/accounts/bcbab329-d3f4-4aad-a9dd-dba369661569/topups` | 1 | 1.62 | 1.62 | 1.62 |
| `http://127.0.0.1:18380/api/v1/accounts/bdffcbf2-7125-426d-a05b-03114d3e2e30/topups` | 1 | 1.37 | 1.37 | 1.37 |
| `http://127.0.0.1:18380/api/v1/accounts/bf3176a2-65e5-4651-91e5-c73581bdb629/topups` | 1 | 1.56 | 1.56 | 1.56 |
| `http://127.0.0.1:18380/api/v1/accounts/bf427321-7436-469c-a11f-0fda56544b54/topups` | 1 | 1.39 | 1.39 | 1.39 |
| `http://127.0.0.1:18380/api/v1/accounts/c5a97a65-008e-4ae7-9461-078fc1eecdd6/topups` | 1 | 1.42 | 1.42 | 1.42 |
| `http://127.0.0.1:18380/api/v1/accounts/c7caec02-d69a-4bda-b648-650033d8ba80/topups` | 1 | 1.33 | 1.33 | 1.33 |
| `http://127.0.0.1:18380/api/v1/accounts/cceed27f-a579-49d1-ab59-8bdc7e3fd1a5/topups` | 1 | 1.33 | 1.33 | 1.33 |
| `http://127.0.0.1:18380/api/v1/accounts/cff57e71-20b9-4d03-8295-2ab29651334b/topups` | 1 | 1.50 | 1.50 | 1.50 |
| `http://127.0.0.1:18380/api/v1/accounts/d241d9ee-8ce5-40f5-8219-a5d7b31b748b/topups` | 1 | 1.36 | 1.36 | 1.36 |
| `http://127.0.0.1:18380/api/v1/accounts/d3e06c00-a7ca-45bf-819f-fb43425fdfe9/topups` | 1 | 1.41 | 1.41 | 1.41 |
| `http://127.0.0.1:18380/api/v1/accounts/d5f16145-c2d3-4c39-84ee-437cd9d3aaa8/topups` | 1 | 6.98 | 6.98 | 6.98 |
| `http://127.0.0.1:18380/api/v1/accounts/e224b4e6-0d32-4e1c-bcf3-93cba2307790/topups` | 1 | 1.45 | 1.45 | 1.45 |
| `http://127.0.0.1:18380/api/v1/accounts/e389a291-6e04-466a-a15d-7ccd150b2679/topups` | 1 | 1.64 | 1.64 | 1.64 |
| `http://127.0.0.1:18380/api/v1/accounts/e74f4c88-55fc-46bd-b80d-af3b3cb3d5ba/topups` | 1 | 1.50 | 1.50 | 1.50 |
| `http://127.0.0.1:18380/api/v1/accounts/eaa7b8f7-703b-4f9f-b87a-75556d48adc8/topups` | 1 | 1.50 | 1.50 | 1.50 |
| `http://127.0.0.1:18380/api/v1/accounts/eb619527-081d-4da0-bdb1-cfc059ede4aa/topups` | 1 | 1.55 | 1.55 | 1.55 |
| `http://127.0.0.1:18380/api/v1/accounts/eb7e0149-5469-40de-bbb9-e7f49be22ff4/topups` | 1 | 1.55 | 1.55 | 1.55 |
| `http://127.0.0.1:18380/api/v1/accounts/ec16867c-3e98-47dd-92e8-78f7381ae965/topups` | 1 | 1.40 | 1.40 | 1.40 |
| `http://127.0.0.1:18380/api/v1/accounts/f7c6980f-d5d0-4884-80b7-f2ee2d579cad/topups` | 1 | 1.38 | 1.38 | 1.38 |
| `http://127.0.0.1:18380/api/v1/accounts/fb5b2af0-6a09-49c0-b386-664e3965c014/topups` | 1 | 1.52 | 1.52 | 1.52 |

## Correctness

- checks: 58447 passed, 0 failed
- unexpected responses: 0
- dropped iterations (load generator could not keep the rate): 0

## Timeline (10 s buckets)

| t (s) | req/s | p50 | p95 | p99 | max | failed | dropped |
|---|---|---|---|---|---|---|---|
| 0 | 60.6 | 1.01 | 2.71 | 9.9 | 25.42 | 0 | 0 |
| 10 | 54.6 | 1.21 | 2.7 | 3.8 | 19.58 | 0 | 0 |
| 20 | 54.3 | 0.92 | 2.9 | 14.42 | 22.27 | 0 | 0 |
| 30 | 55.1 | 1.05 | 2.8 | 4.69 | 25.24 | 0 | 0 |
| 40 | 54.5 | 0.99 | 2.61 | 3.67 | 22.2 | 0 | 0 |
| 50 | 54.8 | 1.33 | 2.64 | 3.96 | 10.19 | 0 | 0 |
| 60 | 50.8 | 0.81 | 2.57 | 3.18 | 5.14 | 0 | 0 |
| 70 | 110.7 | 0.82 | 2.34 | 2.9 | 3.72 | 0 | 0 |
| 80 | 109.3 | 0.75 | 2.3 | 2.69 | 4.78 | 0 | 0 |
| 90 | 109.8 | 0.85 | 2.27 | 2.52 | 2.73 | 0 | 0 |
| 100 | 110.0 | 0.78 | 2.21 | 2.77 | 13.56 | 0 | 0 |
| 110 | 109.1 | 0.78 | 2.19 | 2.51 | 12.99 | 0 | 0 |
| 120 | 63.4 | 0.88 | 2.36 | 2.94 | 4.98 | 0 | 0 |
| 130 | 204.4 | 0.61 | 2.03 | 2.55 | 3.86 | 0 | 0 |
| 140 | 221.0 | 0.58 | 1.97 | 2.43 | 5.44 | 0 | 0 |
| 150 | 219.9 | 0.6 | 1.9 | 2.4 | 10.39 | 0 | 0 |
| 160 | 218.3 | 0.54 | 1.9 | 2.29 | 4.2 | 0 | 0 |
| 170 | 222.2 | 0.57 | 1.96 | 2.42 | 4.95 | 0 | 0 |
| 180 | 219.9 | 0.68 | 1.93 | 2.46 | 16.19 | 0 | 0 |
| 190 | 202.7 | 0.6 | 1.8 | 2.27 | 3.62 | 0 | 0 |
| 200 | 441.4 | 0.64 | 1.82 | 2.72 | 25.77 | 0 | 0 |
| 210 | 439.4 | 0.63 | 1.78 | 2.2 | 16.5 | 0 | 0 |
| 220 | 437.9 | 0.62 | 1.77 | 2.25 | 13.78 | 0 | 0 |
| 230 | 438.9 | 0.65 | 1.85 | 2.6 | 27.09 | 0 | 0 |
| 240 | 443.2 | 0.63 | 1.8 | 2.28 | 11.81 | 0 | 0 |
| 250 | 252.3 | 0.63 | 1.74 | 2.19 | 7.4 | 0 | 0 |

Pool, lock and outbox samples (every 2 s): [`samples.csv`](samples.csv).
