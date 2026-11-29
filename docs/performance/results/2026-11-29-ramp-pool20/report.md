# Load test run

```
profile:          ramp
date:             2026-11-29T11:29:17Z
commit:           6bbfa7a (+ uncommitted changes)
cpu:              11th Gen Intel(R) Core(TM) i7-1185G7 @ 3.00GHz (8 threads)
memory:           14 GiB
os:               Linux 6.17.0-41-generic
docker:           29.7.2
k6:               k6 v2.4.0 (commit/dd9395906d, go1.27.3, linux/amd64)
postgres:         16.16, default config
api pool size:    20 (DB_MAX_CONNS)
users/accounts:   50
load generator:   same machine as the stack (k6 in Docker, host network)

k6 exit code:     0 (non-zero = a threshold failed)
payments:         SUCCESS=93996
ledger entries:   187992
notifications:    93996
outbox pending:   0 after drain
max outbox lag:   34.1 s
max lock waiters: 9
pool waits:       121539 acquires waited, 6257.063661887 s total
reconcile:        yes
```

## Per stage

Each stage lasts 60 s. *Achieved* counts HTTP requests (a retry iteration sends two).

| Stage | Achieved req/s | p50 ms | p95 ms | p99 ms | max ms | Transfer p99 ms | Read p99 ms | Failed |
|---|---|---|---|---|---|---|---|---|
| ramp | 1147 | 2.65 | 219.35 | 311.71 | 481.3 | 268.05 | 335.62 | 0.000% |

## Per endpoint (whole run)

| Endpoint | Requests | p50 ms | p95 ms | p99 ms |
|---|---|---|---|---|
| `GET /accounts/{id}` | 37527 | 0.67 | 198.63 | 245.20 |
| `GET /accounts/{id}/payments` | 37402 | 1.13 | 298.64 | 373.66 |
| `GET /notifications` | 18763 | 1.42 | 202.96 | 251.32 |
| `POST /payments` | 93946 | 4.06 | 216.38 | 268.46 |
| `POST /payments (replay)` | 18839 | 1.40 | 200.06 | 241.75 |
| `http://127.0.0.1:18380/api/v1/accounts` | 50 | 0.73 | 1.33 | 3.73 |
| `http://127.0.0.1:18380/api/v1/accounts/00963b32-36dc-4846-866e-82c55050a791/topups` | 1 | 3.06 | 3.06 | 3.06 |
| `http://127.0.0.1:18380/api/v1/accounts/03fb044c-fee9-4156-9684-ec70cd951fe3/topups` | 1 | 3.30 | 3.30 | 3.30 |
| `http://127.0.0.1:18380/api/v1/accounts/04691795-d7ed-43ce-8127-6cfaea93322c/topups` | 1 | 3.25 | 3.25 | 3.25 |
| `http://127.0.0.1:18380/api/v1/accounts/051f9a53-de7c-4596-8893-c820cae0a0df/topups` | 1 | 1.42 | 1.42 | 1.42 |
| `http://127.0.0.1:18380/api/v1/accounts/05b180b5-d727-4e76-8d0d-c46d04cd9a0c/topups` | 1 | 1.47 | 1.47 | 1.47 |
| `http://127.0.0.1:18380/api/v1/accounts/12b332d4-6464-49e8-a56f-cde470ff27eb/topups` | 1 | 2.46 | 2.46 | 2.46 |
| `http://127.0.0.1:18380/api/v1/accounts/1655860d-9196-41eb-a91b-420ac7a3ce81/topups` | 1 | 2.01 | 2.01 | 2.01 |
| `http://127.0.0.1:18380/api/v1/accounts/1a0c712b-2593-4334-8c32-4f30a6a36d02/topups` | 1 | 1.69 | 1.69 | 1.69 |
| `http://127.0.0.1:18380/api/v1/accounts/1b29e723-756a-4895-99f0-2959ec125d2c/topups` | 1 | 1.65 | 1.65 | 1.65 |
| `http://127.0.0.1:18380/api/v1/accounts/22083ca2-81b5-4829-bcf0-9fd52d2d8fe5/topups` | 1 | 1.58 | 1.58 | 1.58 |
| `http://127.0.0.1:18380/api/v1/accounts/34264dff-3c45-4f1f-8d71-707b0247fe9a/topups` | 1 | 1.67 | 1.67 | 1.67 |
| `http://127.0.0.1:18380/api/v1/accounts/34e93abe-fcdf-4448-ba92-6d9ab07b5db1/topups` | 1 | 2.17 | 2.17 | 2.17 |
| `http://127.0.0.1:18380/api/v1/accounts/38491dce-02b2-4f61-9918-0ede24a9f5eb/topups` | 1 | 2.06 | 2.06 | 2.06 |
| `http://127.0.0.1:18380/api/v1/accounts/3ddf0849-a5af-4845-9d27-e4877b686918/topups` | 1 | 1.94 | 1.94 | 1.94 |
| `http://127.0.0.1:18380/api/v1/accounts/42e935da-f8c4-496f-9abb-1478319b103a/topups` | 1 | 2.33 | 2.33 | 2.33 |
| `http://127.0.0.1:18380/api/v1/accounts/442886fc-21dd-4692-805c-dd5dc3eee97a/topups` | 1 | 1.58 | 1.58 | 1.58 |
| `http://127.0.0.1:18380/api/v1/accounts/4cc1b988-fae2-4ce1-b422-f3085adf36a9/topups` | 1 | 1.53 | 1.53 | 1.53 |
| `http://127.0.0.1:18380/api/v1/accounts/4ccae5f1-2f35-47f1-85fc-a46a64e25f11/topups` | 1 | 1.46 | 1.46 | 1.46 |
| `http://127.0.0.1:18380/api/v1/accounts/51bbaccc-132e-43e0-97c5-2b9f7c0051d0/topups` | 1 | 1.40 | 1.40 | 1.40 |
| `http://127.0.0.1:18380/api/v1/accounts/57cce00e-8230-4446-971d-2617a69c333e/topups` | 1 | 2.06 | 2.06 | 2.06 |
| `http://127.0.0.1:18380/api/v1/accounts/5f628810-0e3f-4f47-bd7a-09193acf367f/topups` | 1 | 1.96 | 1.96 | 1.96 |
| `http://127.0.0.1:18380/api/v1/accounts/60b9b87f-eb2c-4f51-91c0-b95f5a44c7fe/topups` | 1 | 2.23 | 2.23 | 2.23 |
| `http://127.0.0.1:18380/api/v1/accounts/638ecd85-5851-4972-b4d9-02dbbe8a8256/topups` | 1 | 2.59 | 2.59 | 2.59 |
| `http://127.0.0.1:18380/api/v1/accounts/6f6a2c24-c415-41a3-adc9-a1b2aa6f1da9/topups` | 1 | 2.80 | 2.80 | 2.80 |
| `http://127.0.0.1:18380/api/v1/accounts/7286daa6-7d86-4a9d-b330-09bd6fad1a01/topups` | 1 | 1.49 | 1.49 | 1.49 |
| `http://127.0.0.1:18380/api/v1/accounts/72f09fc6-0759-456e-8109-551d9f0e5921/topups` | 1 | 1.47 | 1.47 | 1.47 |
| `http://127.0.0.1:18380/api/v1/accounts/73a5d757-baee-4fc2-bc94-df7201da058f/topups` | 1 | 1.46 | 1.46 | 1.46 |
| `http://127.0.0.1:18380/api/v1/accounts/7865aebb-2cb5-44a4-a2a8-733aee144e84/topups` | 1 | 1.70 | 1.70 | 1.70 |
| `http://127.0.0.1:18380/api/v1/accounts/790f5c66-24e4-486d-af77-93240ffcbc59/topups` | 1 | 1.33 | 1.33 | 1.33 |
| `http://127.0.0.1:18380/api/v1/accounts/7cd737a2-d4a9-4b6b-9101-d6e721832bb6/topups` | 1 | 1.46 | 1.46 | 1.46 |
| `http://127.0.0.1:18380/api/v1/accounts/8fb85786-a24d-4b78-bba1-369d3ce385f9/topups` | 1 | 2.07 | 2.07 | 2.07 |
| `http://127.0.0.1:18380/api/v1/accounts/902aa090-a42f-4382-973e-47660bf74abe/topups` | 1 | 6.56 | 6.56 | 6.56 |
| `http://127.0.0.1:18380/api/v1/accounts/92c17214-16d8-458b-92b9-45efab8adef9/topups` | 1 | 1.57 | 1.57 | 1.57 |
| `http://127.0.0.1:18380/api/v1/accounts/947d7c16-38c8-4358-95db-cb2267dcf396/topups` | 1 | 2.41 | 2.41 | 2.41 |
| `http://127.0.0.1:18380/api/v1/accounts/96d914f9-0458-4faf-9a68-ecfc99b61b4f/topups` | 1 | 1.75 | 1.75 | 1.75 |
| `http://127.0.0.1:18380/api/v1/accounts/9896cffc-018a-4b80-844c-89af2ef6a204/topups` | 1 | 2.50 | 2.50 | 2.50 |
| `http://127.0.0.1:18380/api/v1/accounts/991ff004-843a-4782-9091-64f9f7626df1/topups` | 1 | 2.35 | 2.35 | 2.35 |
| `http://127.0.0.1:18380/api/v1/accounts/9d3747af-6686-4398-b111-1f6bbca1708a/topups` | 1 | 1.40 | 1.40 | 1.40 |
| `http://127.0.0.1:18380/api/v1/accounts/ab954886-40cf-4a2e-9413-7bb775e78004/topups` | 1 | 2.25 | 2.25 | 2.25 |
| `http://127.0.0.1:18380/api/v1/accounts/b301ac46-73e7-47f2-8875-afb522d5760f/topups` | 1 | 2.43 | 2.43 | 2.43 |
| `http://127.0.0.1:18380/api/v1/accounts/b6cc1f6e-491c-465a-8079-78cae135fa0a/topups` | 1 | 1.48 | 1.48 | 1.48 |
| `http://127.0.0.1:18380/api/v1/accounts/b7d8658a-4cde-4707-b2a7-c3dbd3ae8fe9/topups` | 1 | 1.49 | 1.49 | 1.49 |
| `http://127.0.0.1:18380/api/v1/accounts/c1355a61-cb1f-4b67-8aa4-e4e6868aa7a8/topups` | 1 | 2.73 | 2.73 | 2.73 |
| `http://127.0.0.1:18380/api/v1/accounts/c9292b95-304d-48db-ab9a-1436ac414b6a/topups` | 1 | 1.41 | 1.41 | 1.41 |
| `http://127.0.0.1:18380/api/v1/accounts/ccc42c3d-57d5-489f-890c-05ffd14b48ae/topups` | 1 | 1.90 | 1.90 | 1.90 |
| `http://127.0.0.1:18380/api/v1/accounts/d2a6005e-0e87-468d-a091-97d1b5a170de/topups` | 1 | 2.55 | 2.55 | 2.55 |
| `http://127.0.0.1:18380/api/v1/accounts/d38bbb5f-20f5-4ca4-a9fd-8a2b75c2d33b/topups` | 1 | 1.42 | 1.42 | 1.42 |
| `http://127.0.0.1:18380/api/v1/accounts/d953beca-1afb-4f60-9d86-ee7ced345487/topups` | 1 | 2.84 | 2.84 | 2.84 |
| `http://127.0.0.1:18380/api/v1/accounts/e31a1b87-168b-4287-b724-23c5d3acb4b8/topups` | 1 | 2.09 | 2.09 | 2.09 |
| `http://127.0.0.1:18380/api/v1/accounts/ec4ab9c0-49d0-4565-bbfb-63ea04cf7866/topups` | 1 | 1.56 | 1.56 | 1.56 |

## Correctness

- checks: 244155 passed, 0 failed
- unexpected responses: 0
- dropped iterations (load generator could not keep the rate): 1361

## Timeline (10 s buckets)

| t (s) | req/s | p50 | p95 | p99 | max | failed | dropped |
|---|---|---|---|---|---|---|---|
| 0 | 163.3 | 0.76 | 2.37 | 3.24 | 9.75 | 0 | 0 |
| 10 | 275.7 | 0.67 | 2.11 | 3.02 | 10.73 | 0 | 0 |
| 20 | 390.2 | 0.6 | 2.16 | 2.89 | 9.7 | 0 | 0 |
| 30 | 510.3 | 0.72 | 2.09 | 3.05 | 11.47 | 0 | 0 |
| 40 | 625.8 | 0.72 | 2.31 | 3.01 | 11.69 | 0 | 0 |
| 50 | 745.3 | 0.84 | 2.55 | 3.35 | 16.31 | 0 | 0 |
| 60 | 855.1 | 0.89 | 2.83 | 3.99 | 23.68 | 0 | 0 |
| 70 | 974.5 | 1.32 | 4.5 | 34.98 | 175.3 | 0 | 0 |
| 80 | 1084.7 | 1.41 | 4.12 | 8.03 | 26.4 | 0 | 0 |
| 90 | 1206.5 | 1.25 | 3.85 | 6.19 | 16.92 | 0 | 0 |
| 100 | 1324.4 | 1.91 | 6.0 | 14.02 | 43.74 | 0 | 0 |
| 110 | 1442.2 | 2.07 | 7.09 | 12.76 | 35.93 | 0 | 0 |
| 120 | 1556.9 | 2.71 | 11.95 | 29.59 | 84.72 | 0 | 0 |
| 130 | 1651.1 | 3.75 | 86.6 | 124.86 | 212.24 | 0 | 183 |
| 140 | 1780.8 | 4.25 | 40.76 | 60.11 | 137.57 | 0 | 0 |
| 150 | 1858.1 | 7.32 | 150.15 | 193.83 | 229.15 | 0 | 306 |
| 160 | 2012.6 | 55.05 | 126.89 | 163.94 | 204.73 | 0 | 5 |
| 170 | 1998.2 | 210.74 | 335.26 | 403.04 | 481.35 | 0 | 867 |
| 180 | 202.0 | 231.88 | 342.34 | 394.13 | 412.73 | 0 | 0 |

Pool, lock and outbox samples (every 2 s): [`samples.csv`](samples.csv).
