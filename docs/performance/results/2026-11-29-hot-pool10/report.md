# Load test run

```
profile:          hot
date:             2026-11-29T11:36:28Z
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
payments:         SUCCESS=76294
ledger entries:   152588
notifications:    76294
outbox pending:   0 after drain
max outbox lag:   44.7 s
max lock waiters: 9
pool waits:       99702 acquires waited, 48749.831251271 s total
reconcile:        yes
```

## Per stage

Fixed stages last 60 s; `ramp` 180 s and `hot` 120 s (averages over a ramp). *Achieved* counts HTTP requests (a retry iteration sends two).

| Stage | Achieved req/s | p50 ms | p95 ms | p99 ms | max ms | Transfer p99 ms | Read p99 ms | Failed |
|---|---|---|---|---|---|---|---|---|
| hot | 635 | 833.14 | 1328.72 | 1428.56 | 1552.9 | 1428.56 | 0.00 | 0.000% |

## Per endpoint (whole run)

| Endpoint | Requests | p50 ms | p95 ms | p99 ms |
|---|---|---|---|---|
| `POST /payments` | 76244 | 833.14 | 1328.72 | 1428.56 |
| `http://127.0.0.1:18380/api/v1/accounts` | 50 | 0.71 | 1.12 | 3.00 |
| `http://127.0.0.1:18380/api/v1/accounts/00d96385-eca8-4842-9a75-d1498afe1aa7/topups` | 1 | 1.39 | 1.39 | 1.39 |
| `http://127.0.0.1:18380/api/v1/accounts/0a1f22bf-67dc-4243-9ac2-6825cd00ced8/topups` | 1 | 1.39 | 1.39 | 1.39 |
| `http://127.0.0.1:18380/api/v1/accounts/0c13379c-a908-4b67-8f27-69eb598dbc7d/topups` | 1 | 1.82 | 1.82 | 1.82 |
| `http://127.0.0.1:18380/api/v1/accounts/105cea3c-1422-4379-b86d-d67cb392dd52/topups` | 1 | 1.53 | 1.53 | 1.53 |
| `http://127.0.0.1:18380/api/v1/accounts/1606386e-f41b-4757-9ccc-2220f53c6e95/topups` | 1 | 1.37 | 1.37 | 1.37 |
| `http://127.0.0.1:18380/api/v1/accounts/1859bab6-9a82-4947-842a-dc9b307925bb/topups` | 1 | 1.52 | 1.52 | 1.52 |
| `http://127.0.0.1:18380/api/v1/accounts/1b2c8745-3e73-404b-827a-a2cf7cad0909/topups` | 1 | 2.05 | 2.05 | 2.05 |
| `http://127.0.0.1:18380/api/v1/accounts/25e79900-ac52-472d-a5ae-2619e5388e67/topups` | 1 | 1.38 | 1.38 | 1.38 |
| `http://127.0.0.1:18380/api/v1/accounts/26d71990-3d3a-4b6f-a4dc-8f418b47b1ce/topups` | 1 | 7.09 | 7.09 | 7.09 |
| `http://127.0.0.1:18380/api/v1/accounts/314041b5-8186-4e48-9cb8-73af25c8f6cc/topups` | 1 | 1.47 | 1.47 | 1.47 |
| `http://127.0.0.1:18380/api/v1/accounts/3271723e-bebc-43d8-880d-a98cbec4c804/topups` | 1 | 1.76 | 1.76 | 1.76 |
| `http://127.0.0.1:18380/api/v1/accounts/3e9bae68-8e55-4cad-a594-e8eae6937e5e/topups` | 1 | 1.35 | 1.35 | 1.35 |
| `http://127.0.0.1:18380/api/v1/accounts/4255b8c3-9691-46b2-98e6-32a3694bd721/topups` | 1 | 1.46 | 1.46 | 1.46 |
| `http://127.0.0.1:18380/api/v1/accounts/5879f984-23fe-4ec4-9737-3237f6cd95f4/topups` | 1 | 2.75 | 2.75 | 2.75 |
| `http://127.0.0.1:18380/api/v1/accounts/5c218cf4-ec16-4dd0-9b81-b3cba254d900/topups` | 1 | 1.45 | 1.45 | 1.45 |
| `http://127.0.0.1:18380/api/v1/accounts/62d83fa8-cce3-4500-b4de-6f7a3294c7d8/topups` | 1 | 2.97 | 2.97 | 2.97 |
| `http://127.0.0.1:18380/api/v1/accounts/63763fbf-19d4-405e-b7b7-a989ccaea82b/topups` | 1 | 1.54 | 1.54 | 1.54 |
| `http://127.0.0.1:18380/api/v1/accounts/63b5e78b-bc63-40ab-af4e-c0eead43b191/topups` | 1 | 2.37 | 2.37 | 2.37 |
| `http://127.0.0.1:18380/api/v1/accounts/6898edae-143c-4d67-99bd-e2fd2a4a3d42/topups` | 1 | 1.95 | 1.95 | 1.95 |
| `http://127.0.0.1:18380/api/v1/accounts/6d4b88ea-0619-416b-a782-7ca93014033a/topups` | 1 | 2.03 | 2.03 | 2.03 |
| `http://127.0.0.1:18380/api/v1/accounts/76446a66-0718-4df9-a3e7-8f0a9fec47e9/topups` | 1 | 1.89 | 1.89 | 1.89 |
| `http://127.0.0.1:18380/api/v1/accounts/7cbb550d-14f1-4a2c-8f82-f8560612a61b/topups` | 1 | 2.16 | 2.16 | 2.16 |
| `http://127.0.0.1:18380/api/v1/accounts/7cbc3e35-a507-4e1c-8202-6cf5793b0d58/topups` | 1 | 2.65 | 2.65 | 2.65 |
| `http://127.0.0.1:18380/api/v1/accounts/84c7ace3-f530-405e-9bdf-37742f2126b2/topups` | 1 | 1.70 | 1.70 | 1.70 |
| `http://127.0.0.1:18380/api/v1/accounts/8a1a17da-79ea-423a-897e-689dcaac7193/topups` | 1 | 2.50 | 2.50 | 2.50 |
| `http://127.0.0.1:18380/api/v1/accounts/986384ba-1376-4abc-981e-d97b80c28b1a/topups` | 1 | 2.13 | 2.13 | 2.13 |
| `http://127.0.0.1:18380/api/v1/accounts/9878cb64-6cae-4cc4-a28f-03072315585d/topups` | 1 | 1.54 | 1.54 | 1.54 |
| `http://127.0.0.1:18380/api/v1/accounts/9a3bbaf3-9b63-4a84-89c7-e99f505dd921/topups` | 1 | 1.52 | 1.52 | 1.52 |
| `http://127.0.0.1:18380/api/v1/accounts/9da9f1bb-e736-44c8-9ae1-b1df8f3cf8e8/topups` | 1 | 2.31 | 2.31 | 2.31 |
| `http://127.0.0.1:18380/api/v1/accounts/9e0dd070-2c17-4eb4-b6ce-112f2c0db167/topups` | 1 | 1.95 | 1.95 | 1.95 |
| `http://127.0.0.1:18380/api/v1/accounts/a6966078-1188-4c14-8384-e5376c50a678/topups` | 1 | 1.54 | 1.54 | 1.54 |
| `http://127.0.0.1:18380/api/v1/accounts/aba127fe-cf25-434a-99e8-99127e2afd09/topups` | 1 | 1.41 | 1.41 | 1.41 |
| `http://127.0.0.1:18380/api/v1/accounts/b0b182e8-61b1-46cd-b572-66932a8e445e/topups` | 1 | 2.11 | 2.11 | 2.11 |
| `http://127.0.0.1:18380/api/v1/accounts/c90ee9a2-5320-4021-8408-22baa4cbc9a3/topups` | 1 | 1.87 | 1.87 | 1.87 |
| `http://127.0.0.1:18380/api/v1/accounts/ca09cbdf-eb84-4a0c-ac95-0db550026bb5/topups` | 1 | 1.52 | 1.52 | 1.52 |
| `http://127.0.0.1:18380/api/v1/accounts/d1c92198-48b7-4191-be4d-b0caa3511c85/topups` | 1 | 2.41 | 2.41 | 2.41 |
| `http://127.0.0.1:18380/api/v1/accounts/d22a3f39-611d-47a5-8ffd-7d4028d6a226/topups` | 1 | 1.43 | 1.43 | 1.43 |
| `http://127.0.0.1:18380/api/v1/accounts/d253a29e-0ab2-46e8-9033-77d5af8d61ce/topups` | 1 | 2.34 | 2.34 | 2.34 |
| `http://127.0.0.1:18380/api/v1/accounts/d91b4530-f9ec-45b9-8da9-2ff023de3f65/topups` | 1 | 1.45 | 1.45 | 1.45 |
| `http://127.0.0.1:18380/api/v1/accounts/dae1c42b-a241-4483-99d6-ade3b9f0cdc2/topups` | 1 | 2.27 | 2.27 | 2.27 |
| `http://127.0.0.1:18380/api/v1/accounts/debd80fb-7557-4b7b-b9d9-e9bb69cf8a94/topups` | 1 | 1.66 | 1.66 | 1.66 |
| `http://127.0.0.1:18380/api/v1/accounts/e170609d-8362-4302-a2a2-4d0c6c02cb34/topups` | 1 | 2.24 | 2.24 | 2.24 |
| `http://127.0.0.1:18380/api/v1/accounts/e6e78644-a36e-4efc-a78a-df77a3123158/topups` | 1 | 1.38 | 1.38 | 1.38 |
| `http://127.0.0.1:18380/api/v1/accounts/ea39b320-e940-48f8-a670-13800550b609/topups` | 1 | 2.16 | 2.16 | 2.16 |
| `http://127.0.0.1:18380/api/v1/accounts/ed423e71-379c-411c-9ea1-4c9e88348171/topups` | 1 | 2.72 | 2.72 | 2.72 |
| `http://127.0.0.1:18380/api/v1/accounts/ef8a7e4b-46bb-4ed8-aa3e-cfc33c57b7cd/topups` | 1 | 1.42 | 1.42 | 1.42 |
| `http://127.0.0.1:18380/api/v1/accounts/f1657a71-5eb7-4878-a4df-25c6a03cf571/topups` | 1 | 1.50 | 1.50 | 1.50 |
| `http://127.0.0.1:18380/api/v1/accounts/f428f35d-5b10-4b21-9cb7-2310d962b71d/topups` | 1 | 2.37 | 2.37 | 2.37 |
| `http://127.0.0.1:18380/api/v1/accounts/f600bb7b-3493-4f26-959f-002478eb6d94/topups` | 1 | 1.95 | 1.95 | 1.95 |
| `http://127.0.0.1:18380/api/v1/accounts/fc097647-793a-47f5-bba1-275350057eef/topups` | 1 | 1.50 | 1.50 | 1.50 |

## Correctness

- checks: 76244 passed, 0 failed
- unexpected responses: 0
- dropped iterations (load generator could not keep the rate): 19755

## Timeline (10 s buckets)

| t (s) | req/s | p50 | p95 | p99 | max | failed | dropped |
|---|---|---|---|---|---|---|---|
| 0 | 152.6 | 1.56 | 2.69 | 3.47 | 10.36 | 0 | 0 |
| 10 | 266.3 | 1.47 | 2.39 | 3.15 | 8.73 | 0 | 0 |
| 20 | 383.0 | 1.42 | 2.43 | 3.63 | 19.05 | 0 | 0 |
| 30 | 499.6 | 1.73 | 3.11 | 4.42 | 11.14 | 0 | 0 |
| 40 | 616.4 | 2.14 | 4.68 | 14.93 | 58.79 | 0 | 0 |
| 50 | 730.1 | 3.09 | 50.03 | 79.59 | 161.48 | 0 | 0 |
| 60 | 806.9 | 198.4 | 281.97 | 323.62 | 357.76 | 0 | 202 |
| 70 | 743.8 | 839.65 | 1326.53 | 1365.15 | 1457.25 | 0 | 1485 |
| 80 | 819.8 | 1211.88 | 1368.19 | 1393.72 | 1470.23 | 0 | 2631 |
| 90 | 813.2 | 1230.09 | 1388.28 | 1449.08 | 1506.44 | 0 | 3866 |
| 100 | 824.6 | 1205.01 | 1440.79 | 1480.97 | 1552.86 | 0 | 4916 |
| 110 | 817.0 | 1195.74 | 1317.98 | 1383.79 | 1428.98 | 0 | 6162 |
| 120 | 161.1 | 1250.7 | 1394.46 | 1419.88 | 1498.41 | 0 | 493 |

Pool, lock and outbox samples (every 2 s): [`samples.csv`](samples.csv).
