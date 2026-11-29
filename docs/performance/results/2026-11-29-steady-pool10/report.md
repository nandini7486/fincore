# Load test run

```
profile:          steady
date:             2026-11-29T11:43:09Z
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
payments:         SUCCESS=22620
ledger entries:   45240
notifications:    22620
outbox pending:   0 after drain
max outbox lag:   0.9 s
max lock waiters: 0
pool waits:       4 acquires waited, 0.04261792 s total
reconcile:        yes
```

## Per stage

Fixed stages last 60 s; `ramp` 180 s and `hot` 120 s (averages over a ramp). *Achieved* counts HTTP requests (a retry iteration sends two).

| Stage | Achieved req/s | p50 ms | p95 ms | p99 ms | max ms | Transfer p99 ms | Read p99 ms | Failed |
|---|---|---|---|---|---|---|---|---|
| r050 | 55 | 1.01 | 2.60 | 3.54 | 10.9 | 3.93 | 1.36 | 0.000% |
| r100 | 110 | 0.82 | 2.25 | 2.81 | 10.8 | 3.10 | 1.11 | 0.000% |
| r200 | 221 | 0.65 | 2.02 | 2.74 | 10.7 | 3.03 | 1.01 | 0.000% |
| r400 | 440 | 0.72 | 2.12 | 2.81 | 13.4 | 3.21 | 1.10 | 0.000% |

## Per endpoint (whole run)

| Endpoint | Requests | p50 ms | p95 ms | p99 ms |
|---|---|---|---|---|
| `GET /accounts/{id}` | 9011 | 0.29 | 0.67 | 0.87 |
| `GET /accounts/{id}/payments` | 8942 | 0.48 | 0.93 | 1.19 |
| `GET /notifications` | 4480 | 0.50 | 0.93 | 1.17 |
| `POST /payments` | 22570 | 1.55 | 2.52 | 3.23 |
| `POST /payments (replay)` | 4586 | 0.47 | 0.84 | 1.13 |
| `http://127.0.0.1:18380/api/v1/accounts` | 50 | 0.76 | 1.19 | 4.12 |
| `http://127.0.0.1:18380/api/v1/accounts/00b5252f-24bb-4874-a6b7-3c636aec4d6b/topups` | 1 | 1.99 | 1.99 | 1.99 |
| `http://127.0.0.1:18380/api/v1/accounts/07d64822-2ee7-4830-8cfb-052425ff260f/topups` | 1 | 2.84 | 2.84 | 2.84 |
| `http://127.0.0.1:18380/api/v1/accounts/10575302-c35c-4315-a053-53bb60c1ae23/topups` | 1 | 3.38 | 3.38 | 3.38 |
| `http://127.0.0.1:18380/api/v1/accounts/1352058f-5f15-40d1-97b5-96729d2c908a/topups` | 1 | 1.41 | 1.41 | 1.41 |
| `http://127.0.0.1:18380/api/v1/accounts/1677729f-27c7-4b21-8187-99651775fd53/topups` | 1 | 2.52 | 2.52 | 2.52 |
| `http://127.0.0.1:18380/api/v1/accounts/21a97617-a5d8-4bd8-b82b-e8be824cf014/topups` | 1 | 1.54 | 1.54 | 1.54 |
| `http://127.0.0.1:18380/api/v1/accounts/22e90951-8567-4270-a7cc-367a3276eea1/topups` | 1 | 2.73 | 2.73 | 2.73 |
| `http://127.0.0.1:18380/api/v1/accounts/2742d7bd-36cd-461e-b599-8f25d76ca746/topups` | 1 | 2.52 | 2.52 | 2.52 |
| `http://127.0.0.1:18380/api/v1/accounts/2a3a8fce-cf35-4558-8912-6340de9bbaf6/topups` | 1 | 2.26 | 2.26 | 2.26 |
| `http://127.0.0.1:18380/api/v1/accounts/310e35b7-20ca-477f-b72b-798812d7a0f7/topups` | 1 | 2.10 | 2.10 | 2.10 |
| `http://127.0.0.1:18380/api/v1/accounts/3c09797b-0a5b-4777-9e4c-daf8ff0d7109/topups` | 1 | 1.47 | 1.47 | 1.47 |
| `http://127.0.0.1:18380/api/v1/accounts/416cf936-9939-4212-b56e-825c5d5fc9b7/topups` | 1 | 2.73 | 2.73 | 2.73 |
| `http://127.0.0.1:18380/api/v1/accounts/49748e39-14fe-40e1-85e0-6be354e7289f/topups` | 1 | 1.62 | 1.62 | 1.62 |
| `http://127.0.0.1:18380/api/v1/accounts/4c4a5c3f-580b-47c9-8fcf-7262659b959c/topups` | 1 | 1.78 | 1.78 | 1.78 |
| `http://127.0.0.1:18380/api/v1/accounts/519917e7-5a51-40d3-9241-d05f9d40bfa8/topups` | 1 | 1.57 | 1.57 | 1.57 |
| `http://127.0.0.1:18380/api/v1/accounts/54235676-fcb5-47be-88e7-f426d088dd56/topups` | 1 | 2.60 | 2.60 | 2.60 |
| `http://127.0.0.1:18380/api/v1/accounts/54f41f65-892e-4a23-9aaa-06dfdcd941ca/topups` | 1 | 1.87 | 1.87 | 1.87 |
| `http://127.0.0.1:18380/api/v1/accounts/6f021261-68c9-44a9-93f7-dd6145981378/topups` | 1 | 1.53 | 1.53 | 1.53 |
| `http://127.0.0.1:18380/api/v1/accounts/74682973-df96-4975-b00f-ee27f62104c2/topups` | 1 | 2.28 | 2.28 | 2.28 |
| `http://127.0.0.1:18380/api/v1/accounts/7682cf99-3f39-457e-b563-62be939f1a5f/topups` | 1 | 1.66 | 1.66 | 1.66 |
| `http://127.0.0.1:18380/api/v1/accounts/7893c207-5e9f-4f77-a7df-f7590513324c/topups` | 1 | 1.90 | 1.90 | 1.90 |
| `http://127.0.0.1:18380/api/v1/accounts/79fe5139-4eea-4595-bb1c-fb20fd83c95d/topups` | 1 | 1.64 | 1.64 | 1.64 |
| `http://127.0.0.1:18380/api/v1/accounts/7cfc0c21-5f1b-4e72-9b57-6fe51b4f76c6/topups` | 1 | 1.38 | 1.38 | 1.38 |
| `http://127.0.0.1:18380/api/v1/accounts/8a8ce810-8807-433b-a0b4-8c10f9d54fdf/topups` | 1 | 1.87 | 1.87 | 1.87 |
| `http://127.0.0.1:18380/api/v1/accounts/93145dac-d72d-4e77-9936-f280fa0b798c/topups` | 1 | 8.62 | 8.62 | 8.62 |
| `http://127.0.0.1:18380/api/v1/accounts/94828d6c-4623-4e48-881c-d0240fae1de4/topups` | 1 | 1.45 | 1.45 | 1.45 |
| `http://127.0.0.1:18380/api/v1/accounts/94bdfbd9-9c92-4a6e-a500-2089f97e5a17/topups` | 1 | 1.61 | 1.61 | 1.61 |
| `http://127.0.0.1:18380/api/v1/accounts/970be4bb-343b-4e4e-ad1a-aef9b6cca4bd/topups` | 1 | 2.44 | 2.44 | 2.44 |
| `http://127.0.0.1:18380/api/v1/accounts/ac00d256-0f43-4ae6-b3cd-7963cbcc2c84/topups` | 1 | 1.54 | 1.54 | 1.54 |
| `http://127.0.0.1:18380/api/v1/accounts/ac61be12-b50a-49c9-a502-915bfc762d9c/topups` | 1 | 2.86 | 2.86 | 2.86 |
| `http://127.0.0.1:18380/api/v1/accounts/b4a95494-8544-44b9-b10d-9fec0264d82b/topups` | 1 | 2.94 | 2.94 | 2.94 |
| `http://127.0.0.1:18380/api/v1/accounts/c5219c5d-e67c-42cd-a482-2fd9112c79bf/topups` | 1 | 3.18 | 3.18 | 3.18 |
| `http://127.0.0.1:18380/api/v1/accounts/c73e1545-e21c-48dd-84c5-b5259edbf7d8/topups` | 1 | 1.45 | 1.45 | 1.45 |
| `http://127.0.0.1:18380/api/v1/accounts/c8e4c25f-63e9-4423-b3d6-bf23d451d09a/topups` | 1 | 1.47 | 1.47 | 1.47 |
| `http://127.0.0.1:18380/api/v1/accounts/cc905d1f-b6a9-478d-a643-56529d5ae612/topups` | 1 | 1.39 | 1.39 | 1.39 |
| `http://127.0.0.1:18380/api/v1/accounts/cc9277ba-6a3b-4375-a2a4-dc8ab3b7fb1e/topups` | 1 | 2.55 | 2.55 | 2.55 |
| `http://127.0.0.1:18380/api/v1/accounts/cffc67e9-e0ee-4454-871a-fe628442eb0e/topups` | 1 | 2.21 | 2.21 | 2.21 |
| `http://127.0.0.1:18380/api/v1/accounts/d7144865-c30f-40a4-8a27-724d918f636a/topups` | 1 | 1.68 | 1.68 | 1.68 |
| `http://127.0.0.1:18380/api/v1/accounts/d8f968a4-4d33-485d-b484-06170167129f/topups` | 1 | 1.49 | 1.49 | 1.49 |
| `http://127.0.0.1:18380/api/v1/accounts/db69b837-e51f-43f4-9e9f-993edf633bb2/topups` | 1 | 1.51 | 1.51 | 1.51 |
| `http://127.0.0.1:18380/api/v1/accounts/dd3d459b-fc4e-462c-b2ff-42ee1a829214/topups` | 1 | 2.62 | 2.62 | 2.62 |
| `http://127.0.0.1:18380/api/v1/accounts/e09b128a-e234-44fc-93d1-dd144a3bb91b/topups` | 1 | 2.02 | 2.02 | 2.02 |
| `http://127.0.0.1:18380/api/v1/accounts/e1e8c1a4-f7bd-444c-99dd-5acbba4bdb0d/topups` | 1 | 2.11 | 2.11 | 2.11 |
| `http://127.0.0.1:18380/api/v1/accounts/e40af0dd-93ae-46f0-b547-1d4ab06774c2/topups` | 1 | 1.84 | 1.84 | 1.84 |
| `http://127.0.0.1:18380/api/v1/accounts/eb9bd24c-bb0d-454c-b532-240c1ff18c29/topups` | 1 | 2.29 | 2.29 | 2.29 |
| `http://127.0.0.1:18380/api/v1/accounts/ec407d02-f24a-43ed-9d68-31514afb09ce/topups` | 1 | 1.82 | 1.82 | 1.82 |
| `http://127.0.0.1:18380/api/v1/accounts/f0dfe19e-9eb0-432e-bae9-3b2a25745bf6/topups` | 1 | 2.91 | 2.91 | 2.91 |
| `http://127.0.0.1:18380/api/v1/accounts/f11a5101-b758-4e3f-a8c7-d24de91bc145/topups` | 1 | 1.80 | 1.80 | 1.80 |
| `http://127.0.0.1:18380/api/v1/accounts/fe8e6107-deeb-4720-b75e-0a80a24466e7/topups` | 1 | 1.41 | 1.41 | 1.41 |
| `http://127.0.0.1:18380/api/v1/accounts/ffdff7e9-a904-4a9a-87b5-80eee036760b/topups` | 1 | 2.06 | 2.06 | 2.06 |

## Correctness

- checks: 58761 passed, 0 failed
- unexpected responses: 0
- dropped iterations (load generator could not keep the rate): 0

## Timeline (10 s buckets)

| t (s) | req/s | p50 | p95 | p99 | max | failed | dropped |
|---|---|---|---|---|---|---|---|
| 0 | 63.6 | 0.97 | 2.63 | 3.59 | 8.62 | 0 | 0 |
| 10 | 55.3 | 1.04 | 2.63 | 3.45 | 5.94 | 0 | 0 |
| 20 | 54.9 | 1.08 | 2.58 | 3.44 | 8.61 | 0 | 0 |
| 30 | 55.2 | 0.99 | 2.51 | 3.56 | 4.51 | 0 | 0 |
| 40 | 54.9 | 0.98 | 2.57 | 3.54 | 10.89 | 0 | 0 |
| 50 | 55.1 | 1.14 | 2.62 | 3.53 | 4.14 | 0 | 0 |
| 60 | 53.6 | 0.85 | 2.22 | 2.8 | 3.9 | 0 | 0 |
| 70 | 112.3 | 0.9 | 2.26 | 2.86 | 5.47 | 0 | 0 |
| 80 | 110.0 | 0.78 | 2.27 | 2.96 | 3.63 | 0 | 0 |
| 90 | 109.3 | 0.8 | 2.36 | 2.82 | 4.37 | 0 | 0 |
| 100 | 110.0 | 0.87 | 2.22 | 2.91 | 3.98 | 0 | 0 |
| 110 | 111.2 | 0.81 | 2.17 | 2.71 | 10.76 | 0 | 0 |
| 120 | 58.0 | 0.72 | 2.13 | 2.48 | 3.11 | 0 | 0 |
| 130 | 215.4 | 0.59 | 1.97 | 2.79 | 5.26 | 0 | 0 |
| 140 | 221.2 | 0.69 | 2.02 | 2.73 | 3.88 | 0 | 0 |
| 150 | 221.0 | 0.64 | 1.95 | 2.78 | 10.73 | 0 | 0 |
| 160 | 220.3 | 0.67 | 2.08 | 2.72 | 3.81 | 0 | 0 |
| 170 | 219.2 | 0.67 | 2.02 | 2.67 | 4.52 | 0 | 0 |
| 180 | 221.0 | 0.61 | 2.02 | 2.77 | 10.23 | 0 | 0 |
| 190 | 212.7 | 0.67 | 1.96 | 2.51 | 4.17 | 0 | 0 |
| 200 | 439.9 | 0.71 | 2.16 | 3.11 | 13.37 | 0 | 0 |
| 210 | 441.3 | 0.69 | 2.13 | 3.09 | 11.31 | 0 | 0 |
| 220 | 438.2 | 0.74 | 2.16 | 2.8 | 6.34 | 0 | 0 |
| 230 | 443.3 | 0.76 | 2.13 | 2.71 | 10.38 | 0 | 0 |
| 240 | 439.6 | 0.73 | 2.1 | 2.68 | 11.17 | 0 | 0 |
| 250 | 232.4 | 0.7 | 2.1 | 2.53 | 3.39 | 0 | 0 |

Pool, lock and outbox samples (every 2 s): [`samples.csv`](samples.csv).
