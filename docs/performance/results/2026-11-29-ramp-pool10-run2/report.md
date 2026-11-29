# Load test run

```
profile:          ramp
date:             2026-11-29T11:23:32Z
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
payments:         SUCCESS=92918
ledger entries:   185836
notifications:    92918
outbox pending:   0 after drain
max outbox lag:   30.4 s
max lock waiters: 3
pool waits:       175704 acquires waited, 17392.374371074 s total
reconcile:        yes
```

## Per stage

Each stage lasts 60 s. *Achieved* counts HTTP requests (a retry iteration sends two).

| Stage | Achieved req/s | p50 ms | p95 ms | p99 ms | max ms | Transfer p99 ms | Read p99 ms | Failed |
|---|---|---|---|---|---|---|---|---|
| ramp | 1132 | 3.39 | 451.94 | 646.75 | 872.5 | 565.82 | 730.39 | 0.000% |

## Per endpoint (whole run)

| Endpoint | Requests | p50 ms | p95 ms | p99 ms |
|---|---|---|---|---|
| `GET /accounts/{id}` | 36897 | 0.77 | 433.93 | 551.04 |
| `GET /accounts/{id}/payments` | 37086 | 1.30 | 652.58 | 803.44 |
| `GET /notifications` | 18422 | 1.59 | 433.19 | 558.35 |
| `POST /payments` | 92868 | 4.72 | 441.67 | 565.19 |
| `POST /payments (replay)` | 18463 | 1.62 | 434.05 | 552.90 |
| `http://127.0.0.1:18380/api/v1/accounts` | 50 | 0.96 | 1.29 | 3.68 |
| `http://127.0.0.1:18380/api/v1/accounts/00d0b098-7db7-4401-a8cc-b7f4c5114d69/topups` | 1 | 2.62 | 2.62 | 2.62 |
| `http://127.0.0.1:18380/api/v1/accounts/053ffff0-9ae5-4785-a73d-a17ba041f2d6/topups` | 1 | 2.04 | 2.04 | 2.04 |
| `http://127.0.0.1:18380/api/v1/accounts/0f10b3d0-2415-4e73-858f-a59dd3af348f/topups` | 1 | 1.88 | 1.88 | 1.88 |
| `http://127.0.0.1:18380/api/v1/accounts/0f3e406b-d7ce-4d98-86d2-11d83c89c627/topups` | 1 | 2.60 | 2.60 | 2.60 |
| `http://127.0.0.1:18380/api/v1/accounts/17290b79-5ddb-4177-892c-e47f00c008be/topups` | 1 | 2.10 | 2.10 | 2.10 |
| `http://127.0.0.1:18380/api/v1/accounts/1fa688d0-bd2a-49ce-b955-b9abd86c4cad/topups` | 1 | 3.08 | 3.08 | 3.08 |
| `http://127.0.0.1:18380/api/v1/accounts/25b91447-187c-4a97-9829-87d06bb179e6/topups` | 1 | 2.20 | 2.20 | 2.20 |
| `http://127.0.0.1:18380/api/v1/accounts/28f6d384-5977-4984-bced-17591a3ef08a/topups` | 1 | 2.88 | 2.88 | 2.88 |
| `http://127.0.0.1:18380/api/v1/accounts/2a35a184-578c-46d8-b5e5-e919e566f3b8/topups` | 1 | 2.14 | 2.14 | 2.14 |
| `http://127.0.0.1:18380/api/v1/accounts/30f243e2-e28f-4502-a9ea-bcf4e4cd275b/topups` | 1 | 1.79 | 1.79 | 1.79 |
| `http://127.0.0.1:18380/api/v1/accounts/3f96df65-038a-47af-90b6-f1b3b194336e/topups` | 1 | 1.86 | 1.86 | 1.86 |
| `http://127.0.0.1:18380/api/v1/accounts/409fc1e8-6b93-466d-a87b-da84b68c1ede/topups` | 1 | 2.80 | 2.80 | 2.80 |
| `http://127.0.0.1:18380/api/v1/accounts/43232013-4ec8-438f-ac77-862d1b8dc92c/topups` | 1 | 2.86 | 2.86 | 2.86 |
| `http://127.0.0.1:18380/api/v1/accounts/4405b993-289a-4ecc-b34a-595f8aa5f17e/topups` | 1 | 3.10 | 3.10 | 3.10 |
| `http://127.0.0.1:18380/api/v1/accounts/4727877c-6446-43c2-914e-da2bd2223442/topups` | 1 | 3.08 | 3.08 | 3.08 |
| `http://127.0.0.1:18380/api/v1/accounts/49fce87a-9dd1-4f4f-8771-9aa627c4bf07/topups` | 1 | 3.10 | 3.10 | 3.10 |
| `http://127.0.0.1:18380/api/v1/accounts/4d05c06c-7b67-4cfe-a729-4f6878a09697/topups` | 1 | 2.41 | 2.41 | 2.41 |
| `http://127.0.0.1:18380/api/v1/accounts/5005ba66-c306-4e42-98ef-25c80e20a923/topups` | 1 | 2.44 | 2.44 | 2.44 |
| `http://127.0.0.1:18380/api/v1/accounts/5d1557cb-6f4d-463c-b759-38c81bfe16ad/topups` | 1 | 2.05 | 2.05 | 2.05 |
| `http://127.0.0.1:18380/api/v1/accounts/5fda6dda-9225-4c5f-9770-f6ab3662ed64/topups` | 1 | 3.12 | 3.12 | 3.12 |
| `http://127.0.0.1:18380/api/v1/accounts/6be0771c-06c0-4e87-ac07-4fda6742f2cd/topups` | 1 | 2.30 | 2.30 | 2.30 |
| `http://127.0.0.1:18380/api/v1/accounts/72b13ca8-0ae4-4b33-be9f-f17160d1137d/topups` | 1 | 2.39 | 2.39 | 2.39 |
| `http://127.0.0.1:18380/api/v1/accounts/72d7386c-19d0-4ba7-8101-f22b2de84825/topups` | 1 | 2.12 | 2.12 | 2.12 |
| `http://127.0.0.1:18380/api/v1/accounts/74881ffc-b1cf-4454-aae6-f7173dff97f6/topups` | 1 | 3.48 | 3.48 | 3.48 |
| `http://127.0.0.1:18380/api/v1/accounts/7c178852-aa6d-4a7d-969b-176807a07b51/topups` | 1 | 1.63 | 1.63 | 1.63 |
| `http://127.0.0.1:18380/api/v1/accounts/7c982219-e42e-4cf4-a511-c45202edb612/topups` | 1 | 2.35 | 2.35 | 2.35 |
| `http://127.0.0.1:18380/api/v1/accounts/7d5cfe44-b189-4fd3-a987-f3021f9171fc/topups` | 1 | 2.40 | 2.40 | 2.40 |
| `http://127.0.0.1:18380/api/v1/accounts/876abc92-02b8-40a7-b205-c67c1464e526/topups` | 1 | 2.39 | 2.39 | 2.39 |
| `http://127.0.0.1:18380/api/v1/accounts/8948d686-fbc8-4f7c-9117-c75ff44ec9a1/topups` | 1 | 2.25 | 2.25 | 2.25 |
| `http://127.0.0.1:18380/api/v1/accounts/8e5c0ccf-484e-44ae-a30f-d4974a0a9d09/topups` | 1 | 2.52 | 2.52 | 2.52 |
| `http://127.0.0.1:18380/api/v1/accounts/90347666-6f17-4515-9e88-09fd1cfb95c9/topups` | 1 | 2.29 | 2.29 | 2.29 |
| `http://127.0.0.1:18380/api/v1/accounts/944f5b1e-1e37-433d-a0ec-6235ca4ab151/topups` | 1 | 2.71 | 2.71 | 2.71 |
| `http://127.0.0.1:18380/api/v1/accounts/999e1c78-7805-42c3-8670-5cb809fc723c/topups` | 1 | 2.30 | 2.30 | 2.30 |
| `http://127.0.0.1:18380/api/v1/accounts/a0157513-862f-4a2a-9a89-4c0122c9cd53/topups` | 1 | 2.02 | 2.02 | 2.02 |
| `http://127.0.0.1:18380/api/v1/accounts/a55b0cec-f20c-45fa-9acd-bfe3c730628c/topups` | 1 | 3.19 | 3.19 | 3.19 |
| `http://127.0.0.1:18380/api/v1/accounts/a570f399-b262-4b15-ac4f-1f27d81a1d47/topups` | 1 | 2.61 | 2.61 | 2.61 |
| `http://127.0.0.1:18380/api/v1/accounts/ad4b70ed-91bd-4a0f-81d6-8a1fa4dd11e5/topups` | 1 | 2.42 | 2.42 | 2.42 |
| `http://127.0.0.1:18380/api/v1/accounts/aeebd12b-82c8-4abf-add2-47bb34fec198/topups` | 1 | 1.93 | 1.93 | 1.93 |
| `http://127.0.0.1:18380/api/v1/accounts/b60ae117-f78b-414c-aa37-fa699b68af58/topups` | 1 | 2.22 | 2.22 | 2.22 |
| `http://127.0.0.1:18380/api/v1/accounts/bba49738-5bc5-475e-9fc8-997fed8c9140/topups` | 1 | 2.01 | 2.01 | 2.01 |
| `http://127.0.0.1:18380/api/v1/accounts/bd5ef63b-6d0a-4e05-9d73-09bf698593c2/topups` | 1 | 2.46 | 2.46 | 2.46 |
| `http://127.0.0.1:18380/api/v1/accounts/c4193779-bd8a-4993-aa11-70cf21933213/topups` | 1 | 2.32 | 2.32 | 2.32 |
| `http://127.0.0.1:18380/api/v1/accounts/c9ce647f-fccb-4f3a-bd83-21d20a058c3d/topups` | 1 | 3.26 | 3.26 | 3.26 |
| `http://127.0.0.1:18380/api/v1/accounts/d0d4ef73-fd75-4c00-89c1-66d0e997030c/topups` | 1 | 2.70 | 2.70 | 2.70 |
| `http://127.0.0.1:18380/api/v1/accounts/d53a5096-3be7-451d-8654-236ac2acc1c4/topups` | 1 | 2.20 | 2.20 | 2.20 |
| `http://127.0.0.1:18380/api/v1/accounts/dc356961-50ed-453d-86aa-1ef34e611fe5/topups` | 1 | 2.78 | 2.78 | 2.78 |
| `http://127.0.0.1:18380/api/v1/accounts/ebb112c2-f0fb-4850-b259-359026447911/topups` | 1 | 1.96 | 1.96 | 1.96 |
| `http://127.0.0.1:18380/api/v1/accounts/f1cf5f05-fb5d-4104-873c-e2c91d93108b/topups` | 1 | 8.19 | 8.19 | 8.19 |
| `http://127.0.0.1:18380/api/v1/accounts/f48c150f-0eeb-46fa-9ff5-682da6031ecb/topups` | 1 | 2.08 | 2.08 | 2.08 |
| `http://127.0.0.1:18380/api/v1/accounts/fc6eeecb-51c3-47d4-8ec5-1d0a150b44e9/topups` | 1 | 2.09 | 2.09 | 2.09 |

## Correctness

- checks: 240662 passed, 0 failed
- unexpected responses: 0
- dropped iterations (load generator could not keep the rate): 3726

## Timeline (10 s buckets)

| t (s) | req/s | p50 | p95 | p99 | max | failed | dropped |
|---|---|---|---|---|---|---|---|
| 0 | 164.8 | 0.85 | 2.4 | 3.23 | 11.5 | 0 | 0 |
| 10 | 274.2 | 0.65 | 2.17 | 3.13 | 17.11 | 0 | 0 |
| 20 | 391.4 | 0.65 | 2.09 | 2.86 | 5.77 | 0 | 0 |
| 30 | 509.0 | 0.7 | 2.2 | 3.04 | 11.19 | 0 | 0 |
| 40 | 624.1 | 0.77 | 2.45 | 3.14 | 15.76 | 0 | 0 |
| 50 | 744.7 | 0.83 | 2.73 | 3.8 | 22.01 | 0 | 0 |
| 60 | 859.7 | 0.99 | 2.99 | 5.04 | 17.71 | 0 | 0 |
| 70 | 973.2 | 1.34 | 4.3 | 9.61 | 41.47 | 0 | 0 |
| 80 | 1094.0 | 1.31 | 3.93 | 6.57 | 18.93 | 0 | 0 |
| 90 | 1209.5 | 1.62 | 4.98 | 9.64 | 23.78 | 0 | 0 |
| 100 | 1316.7 | 1.66 | 5.29 | 8.85 | 46.95 | 0 | 0 |
| 110 | 1438.4 | 2.84 | 28.78 | 50.2 | 80.99 | 0 | 0 |
| 120 | 1554.2 | 3.39 | 34.57 | 58.7 | 86.27 | 0 | 4 |
| 130 | 1653.6 | 16.88 | 103.47 | 133.37 | 187.92 | 0 | 210 |
| 140 | 1760.1 | 21.55 | 190.08 | 229.11 | 299.27 | 0 | 296 |
| 150 | 1805.0 | 60.07 | 281.07 | 351.55 | 447.81 | 0 | 407 |
| 160 | 1891.1 | 199.06 | 415.4 | 594.72 | 644.41 | 0 | 764 |
| 170 | 1893.2 | 447.84 | 718.75 | 833.46 | 872.47 | 0 | 1986 |
| 180 | 226.7 | 442.85 | 706.16 | 845.51 | 863.8 | 0 | 59 |

Pool, lock and outbox samples (every 2 s): [`samples.csv`](samples.csv).
