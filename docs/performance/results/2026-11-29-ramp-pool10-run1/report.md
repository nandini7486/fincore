# Load test run

```
profile:          ramp
date:             2026-11-29T11:17:55Z
commit:           6bbfa7a (+ uncommitted changes)
cpu:              11th Gen Intel(R) Core(TM) i7-1185G7 @ 3.00GHz (8 threads)
memory:           14 GiB
os:               Linux 6.17.0-41-generic
docker:           29.7.2
k6:               k6 v2.4.0 (commit/dd9395906d, go1.27.3, linux/amd64)
postgres:         16.16, default config
api pool size:    10 (DB_MAX_CONNS)
users/accounts:   50
load generator:   same machine as the stack (k6 in Docker, host network)

k6 exit code:     0 (non-zero = a threshold failed)
payments:         SUCCESS=92340
ledger entries:   184680
notifications:    92340
outbox pending:   0 after drain
max outbox lag:   29.5 s
max lock waiters: 3
pool waits:       158985 acquires waited, 15383.154637558 s total
reconcile:        yes
```

## Per stage

Each stage lasts 60 s. *Achieved* counts HTTP requests (a retry iteration sends two).

| Stage | Achieved req/s | p50 ms | p95 ms | p99 ms | max ms | Transfer p99 ms | Read p99 ms | Failed |
|---|---|---|---|---|---|---|---|---|
| ramp | 1128 | 3.08 | 440.24 | 630.79 | 1395.0 | 589.59 | 727.85 | 0.000% |

## Per endpoint (whole run)

| Endpoint | Requests | p50 ms | p95 ms | p99 ms |
|---|---|---|---|---|
| `GET /accounts/{id}` | 36906 | 0.71 | 410.71 | 574.44 |
| `GET /accounts/{id}/payments` | 37002 | 1.19 | 619.38 | 840.54 |
| `GET /notifications` | 18493 | 1.48 | 411.80 | 575.80 |
| `POST /payments` | 92290 | 4.34 | 420.34 | 589.21 |
| `POST /payments (replay)` | 18341 | 1.50 | 407.61 | 574.37 |
| `http://127.0.0.1:18380/api/v1/accounts` | 50 | 0.62 | 0.84 | 3.11 |
| `http://127.0.0.1:18380/api/v1/accounts/0dfcce93-5f0a-443c-984a-681338e44535/topups` | 1 | 5.44 | 5.44 | 5.44 |
| `http://127.0.0.1:18380/api/v1/accounts/13e53260-6ac8-4c22-b8e2-bf0a5eb0d80f/topups` | 1 | 1.46 | 1.46 | 1.46 |
| `http://127.0.0.1:18380/api/v1/accounts/147ebc87-be05-4206-80dc-93ff75ae9f90/topups` | 1 | 1.33 | 1.33 | 1.33 |
| `http://127.0.0.1:18380/api/v1/accounts/16214507-9712-4249-bcaf-03d215555f0d/topups` | 1 | 1.52 | 1.52 | 1.52 |
| `http://127.0.0.1:18380/api/v1/accounts/24a9f087-c77c-4d62-89e4-dc027b49cbfe/topups` | 1 | 1.41 | 1.41 | 1.41 |
| `http://127.0.0.1:18380/api/v1/accounts/25b18051-cc38-4140-9814-43466ee35fbf/topups` | 1 | 1.59 | 1.59 | 1.59 |
| `http://127.0.0.1:18380/api/v1/accounts/313bdbbc-56a5-448b-b4fb-21d26b8ce3f1/topups` | 1 | 1.38 | 1.38 | 1.38 |
| `http://127.0.0.1:18380/api/v1/accounts/316f0a9d-13e8-42d7-afaf-90532ae50537/topups` | 1 | 1.51 | 1.51 | 1.51 |
| `http://127.0.0.1:18380/api/v1/accounts/335c2b56-1727-40ad-a6c8-5c2520e62c76/topups` | 1 | 1.41 | 1.41 | 1.41 |
| `http://127.0.0.1:18380/api/v1/accounts/3672245a-83ee-4c54-b558-ccb03ecafa67/topups` | 1 | 1.40 | 1.40 | 1.40 |
| `http://127.0.0.1:18380/api/v1/accounts/36c765f7-6bc4-46e8-bd3b-9404266fa444/topups` | 1 | 1.51 | 1.51 | 1.51 |
| `http://127.0.0.1:18380/api/v1/accounts/3a647aa8-a59a-4ec9-8e18-adafdd25f5d1/topups` | 1 | 1.39 | 1.39 | 1.39 |
| `http://127.0.0.1:18380/api/v1/accounts/3af616d6-2599-41e7-b9f9-4d3df5159390/topups` | 1 | 1.55 | 1.55 | 1.55 |
| `http://127.0.0.1:18380/api/v1/accounts/3bf106fc-1aba-4dd5-b157-b6902783e465/topups` | 1 | 1.70 | 1.70 | 1.70 |
| `http://127.0.0.1:18380/api/v1/accounts/3ca82319-cd5d-4c76-93aa-7bdb92328add/topups` | 1 | 1.40 | 1.40 | 1.40 |
| `http://127.0.0.1:18380/api/v1/accounts/3e9900eb-7620-4e02-896f-d056c095a9d6/topups` | 1 | 1.61 | 1.61 | 1.61 |
| `http://127.0.0.1:18380/api/v1/accounts/3f1e3e6c-e438-431b-ae94-6a7ee97d67f1/topups` | 1 | 1.90 | 1.90 | 1.90 |
| `http://127.0.0.1:18380/api/v1/accounts/42791eb4-927f-4a15-9447-727264204bfb/topups` | 1 | 2.04 | 2.04 | 2.04 |
| `http://127.0.0.1:18380/api/v1/accounts/44818189-8b26-4cd8-a56a-e5e280f2f69e/topups` | 1 | 1.40 | 1.40 | 1.40 |
| `http://127.0.0.1:18380/api/v1/accounts/5126466e-8c37-46af-b338-97c7b6b90947/topups` | 1 | 1.58 | 1.58 | 1.58 |
| `http://127.0.0.1:18380/api/v1/accounts/55524f87-b6bc-4bbc-8dfb-bbba4f365d11/topups` | 1 | 1.36 | 1.36 | 1.36 |
| `http://127.0.0.1:18380/api/v1/accounts/55bee830-3ea2-4f3f-9b7a-82afcba7a13d/topups` | 1 | 1.96 | 1.96 | 1.96 |
| `http://127.0.0.1:18380/api/v1/accounts/562e3f67-00f3-4087-b489-d2d393292a59/topups` | 1 | 1.36 | 1.36 | 1.36 |
| `http://127.0.0.1:18380/api/v1/accounts/590ef834-f279-4281-8e72-693a1c2d26ae/topups` | 1 | 1.58 | 1.58 | 1.58 |
| `http://127.0.0.1:18380/api/v1/accounts/6f756ab9-dbba-4245-94bd-d4cd77178e20/topups` | 1 | 1.50 | 1.50 | 1.50 |
| `http://127.0.0.1:18380/api/v1/accounts/753cb588-15ea-435a-89b6-0fadc23ae5a2/topups` | 1 | 1.43 | 1.43 | 1.43 |
| `http://127.0.0.1:18380/api/v1/accounts/79bedb1b-11df-417c-bb45-26229157d5fa/topups` | 1 | 1.68 | 1.68 | 1.68 |
| `http://127.0.0.1:18380/api/v1/accounts/80f63c09-e475-4d00-b58a-e78dfea983d1/topups` | 1 | 1.55 | 1.55 | 1.55 |
| `http://127.0.0.1:18380/api/v1/accounts/837f7e7e-bdc2-42f6-8a76-c2eb15364bae/topups` | 1 | 1.52 | 1.52 | 1.52 |
| `http://127.0.0.1:18380/api/v1/accounts/84043048-bfbb-4ea8-ad5a-7d5f0ed10321/topups` | 1 | 1.43 | 1.43 | 1.43 |
| `http://127.0.0.1:18380/api/v1/accounts/89f1012f-a81d-47f5-acdd-c808fb7db114/topups` | 1 | 1.45 | 1.45 | 1.45 |
| `http://127.0.0.1:18380/api/v1/accounts/8ed56bba-e5e3-415d-af30-a21ad49b6fa2/topups` | 1 | 1.94 | 1.94 | 1.94 |
| `http://127.0.0.1:18380/api/v1/accounts/927ad4cc-fe32-42ea-b0f5-f4b3c08196af/topups` | 1 | 1.44 | 1.44 | 1.44 |
| `http://127.0.0.1:18380/api/v1/accounts/92b8addc-54ac-42ae-a97e-ddbe832e26d4/topups` | 1 | 1.61 | 1.61 | 1.61 |
| `http://127.0.0.1:18380/api/v1/accounts/92c947a2-543e-4f2c-a667-be49c1886b8f/topups` | 1 | 1.59 | 1.59 | 1.59 |
| `http://127.0.0.1:18380/api/v1/accounts/a7408673-5bc2-4f87-9182-cfaf2fe7f0d7/topups` | 1 | 1.74 | 1.74 | 1.74 |
| `http://127.0.0.1:18380/api/v1/accounts/ab52fc72-3bff-408c-9d45-23165faf3a3f/topups` | 1 | 1.78 | 1.78 | 1.78 |
| `http://127.0.0.1:18380/api/v1/accounts/ac4ac747-2eae-43f0-8ac6-beb1e56caf4b/topups` | 1 | 1.45 | 1.45 | 1.45 |
| `http://127.0.0.1:18380/api/v1/accounts/bb0f9587-2235-4b8e-94d7-654e46deca40/topups` | 1 | 1.38 | 1.38 | 1.38 |
| `http://127.0.0.1:18380/api/v1/accounts/bd07e0f6-ecde-4bb5-8112-4b297f06b535/topups` | 1 | 2.08 | 2.08 | 2.08 |
| `http://127.0.0.1:18380/api/v1/accounts/c128db5b-66bc-48d7-9a3c-f34095bf7f65/topups` | 1 | 1.58 | 1.58 | 1.58 |
| `http://127.0.0.1:18380/api/v1/accounts/c6f02133-b373-4792-9d42-326fd366d35a/topups` | 1 | 2.04 | 2.04 | 2.04 |
| `http://127.0.0.1:18380/api/v1/accounts/d3edc7c4-c455-451f-ac33-28a23a2e6f6b/topups` | 1 | 1.79 | 1.79 | 1.79 |
| `http://127.0.0.1:18380/api/v1/accounts/d631a27d-cdcf-4db3-b061-56f6387a11e2/topups` | 1 | 1.96 | 1.96 | 1.96 |
| `http://127.0.0.1:18380/api/v1/accounts/d6b71b69-4f3c-4d0f-99bb-f4764de343d6/topups` | 1 | 1.47 | 1.47 | 1.47 |
| `http://127.0.0.1:18380/api/v1/accounts/de5a47a7-8716-456a-9127-5ed8b7bc938f/topups` | 1 | 1.84 | 1.84 | 1.84 |
| `http://127.0.0.1:18380/api/v1/accounts/e2963ec1-129b-49d9-b85c-25cd54118fa4/topups` | 1 | 1.50 | 1.50 | 1.50 |
| `http://127.0.0.1:18380/api/v1/accounts/ee203c9b-3d0b-431f-9caa-60f1a2172deb/topups` | 1 | 1.35 | 1.35 | 1.35 |
| `http://127.0.0.1:18380/api/v1/accounts/f974db5b-44b8-4a5a-8a1f-f178c5c3c105/topups` | 1 | 2.25 | 2.25 | 2.25 |
| `http://127.0.0.1:18380/api/v1/accounts/ffac0907-88bf-4960-b554-2fe1ddd5ce8f/topups` | 1 | 1.40 | 1.40 | 1.40 |

## Correctness

- checks: 239714 passed, 0 failed
- unexpected responses: 0
- dropped iterations (load generator could not keep the rate): 4307

## Timeline (10 s buckets)

| t (s) | req/s | p50 | p95 | p99 | max | failed | dropped |
|---|---|---|---|---|---|---|---|
| 0 | 154.9 | 0.7 | 2.22 | 3.01 | 11.91 | 0 | 0 |
| 10 | 273.6 | 0.63 | 1.98 | 2.74 | 12.15 | 0 | 0 |
| 20 | 387.6 | 0.57 | 1.85 | 2.47 | 5.7 | 0 | 0 |
| 30 | 501.8 | 0.66 | 2.03 | 2.86 | 10.58 | 0 | 0 |
| 40 | 616.8 | 0.71 | 2.31 | 2.95 | 18.03 | 0 | 0 |
| 50 | 593.1 | 2.59 | 820.39 | 1216.64 | 1395.04 | 0 | 1280 |
| 60 | 852.5 | 0.9 | 2.88 | 4.15 | 15.68 | 0 | 0 |
| 70 | 969.8 | 1.08 | 3.31 | 5.41 | 20.96 | 0 | 0 |
| 80 | 1082.8 | 1.19 | 3.57 | 5.88 | 19.2 | 0 | 0 |
| 90 | 1197.6 | 1.54 | 4.61 | 9.75 | 28.75 | 0 | 0 |
| 100 | 1318.9 | 2.03 | 8.25 | 17.26 | 39.42 | 0 | 0 |
| 110 | 1438.1 | 2.56 | 41.18 | 83.59 | 124.25 | 0 | 0 |
| 120 | 1549.7 | 2.73 | 11.13 | 38.12 | 84.35 | 0 | 0 |
| 130 | 1647.5 | 4.0 | 77.74 | 102.44 | 141.03 | 0 | 0 |
| 140 | 1785.7 | 5.59 | 155.97 | 212.13 | 277.14 | 0 | 56 |
| 150 | 1860.6 | 44.63 | 224.13 | 303.59 | 391.41 | 0 | 280 |
| 160 | 1897.0 | 131.88 | 386.04 | 482.56 | 504.72 | 0 | 622 |
| 170 | 1872.3 | 424.97 | 660.03 | 843.32 | 924.22 | 0 | 1873 |
| 180 | 312.9 | 425.95 | 828.55 | 846.62 | 855.63 | 0 | 196 |

Pool, lock and outbox samples (every 2 s): [`samples.csv`](samples.csv).
