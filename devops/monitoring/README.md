# FinCore monitoring

Prometheus, Alertmanager and Grafana for the local stack (Phase 8,
[ADR 0009](../../docs/decisions/0009-monitoring-and-alerting.md)). It is
opt-in with a Compose profile, and everything here is code: no clicking in
UIs to set it up.

```sh
docker compose -f devops/docker-compose.yml --profile monitoring up -d --build --wait
```

| UI | URL (127.0.0.1 only) | Login |
|---|---|---|
| Grafana: dashboard **FinCore → FinCore overview** | http://127.0.0.1:3000 | `admin` / `GRAFANA_ADMIN_PASSWORD` (default `fincore_local_dev`) |
| Prometheus: queries, targets, rules, alerts | http://127.0.0.1:19090 | none (local only) |
| Alertmanager: firing and inhibited alerts | http://127.0.0.1:19093 | none (local only) |

## What is here

| Path | What |
|---|---|
| `prometheus/prometheus.yml` | Scrapes the API (`:9090`), worker (`:9091`), Prometheus and Alertmanager every 5 s |
| `prometheus/rules/fincore.yml` | 3 recording rules, 13 alerts (money, availability, outbox, security) |
| `prometheus/tests/` | `generate.py` → `fincore_test.yml`: promtool unit tests, a firing test for every alert plus must-not-fire cases |
| `alertmanager/alertmanager.yml` | Routing by severity; inhibition so one outage pages once; receivers are a no-op locally (Slack/email example inside) |
| `grafana/generate.py` | → `grafana/dashboards/fincore-overview.json` (23 panels) |
| `grafana/provisioning/` | Datasources (Prometheus, Alertmanager) and the dashboard provider |
| `RUNBOOK.md` | What each alert means and what to do; every alert links here |

## Alerts

| Alert | Severity | Fires when |
|---|---|---|
| FinCoreBooksUnbalanced | critical | Periodic reconciliation finds the books do not balance |
| FinCoreReconcileStale | warning | No completed reconciliation for 15 min |
| FinCoreAPIDown / FinCoreWorkerDown | critical | Not scrapable for 1 min (or the target is missing) |
| FinCoreDatabaseUnavailable | critical | `/readyz` returns 503 for 1 min |
| FinCoreHigh5xxRate | critical | > 1% 5xx for 5 min, with > 0.1 req/s |
| FinCoreHighLatency | warning | p99 > 250 ms for 10 min (baseline ~3 ms) |
| FinCoreDBPoolSaturated | warning | > 0.5 s/s waiting for a connection for 10 min |
| FinCoreOutboxLagging / Stuck | warning / critical | Oldest undelivered event > 1 min / > 10 min, for 5 min |
| FinCoreOutboxFailingEvents | warning | Events failing for 15 min |
| FinCoreOutboxBacklogUnknown | warning | The backlog cannot be measured for 5 min |
| FinCoreCredentialAttack | warning | > 0.2 refused credential attempts/s for 10 min |

Thresholds come from the measured baseline in `docs/performance`, not from guesses.

## Changing things

- **Rules:** edit `rules/fincore.yml`, add a firing test (and a must-not-fire
  case) in `tests/generate.py`, add a `RUNBOOK.md` section, then run
  `python3 devops/monitoring/prometheus/tests/generate.py`. The generator refuses
  an alert without a firing test or with a broken runbook link.
- **Dashboard:** edit `grafana/generate.py` and run it. The UI is read-only on
  purpose (`allowUiUpdates: false`).
- **Check:** `devops/scripts/monitoring-lint.sh` (static, ~10 s) and
  `devops/scripts/monitoring-check.sh` (live, ~2.5 min). Both run in CI and in the gate.
