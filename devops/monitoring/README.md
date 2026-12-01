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
| `prometheus/rules/fincore.yml` | Recording rules and alerts (money, availability, outbox, security) |
| `prometheus/slo/generate.py` | → `prometheus/rules/slo.yml`: the two SLOs and their burn-rate alerts ([ADR 0010](../../docs/decisions/0010-slos-and-burn-rate-alerts.md)) |
| `prometheus/tests/` | `generate.py` → `fincore_test.yml`: promtool unit tests, a firing test for every alert plus must-not-fire cases |
| `alertmanager/alertmanager.yml` | Routing by severity; inhibition so one outage pages once; one local receiver that delivers nowhere (examples inside) |
| `grafana/generate.py` | → `grafana/dashboards/`: **FinCore overview** and **FinCore SLOs** |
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
| FinCoreCredentialAttack | warning | > 0.2 refused credential attempts/s (bad tokens per IP, passwords per account or per IP) for 10 min |
| FinCoreAvailabilityBudgetBurnFast / Slow | critical / warning | 5xx burning the 99.9% budget at 14.4× (1h&5m) or 6× (6h&30m) / 3× (1d&2h) or 1× (3d&6h) |
| FinCoreLatencyBudgetBurnFast / Slow | critical / warning | requests > 100 ms burning the 99% budget, same windows |

Thresholds come from the measured baseline in `docs/performance`, not from guesses.

## Changing things

- **SLOs:** edit `slo/generate.py` and run it, then regenerate the tests.
- **Rules:** edit `rules/fincore.yml`, add a firing test (and a must-not-fire
  case) in `tests/generate.py`, add a `RUNBOOK.md` section, then run
  `python3 devops/monitoring/prometheus/tests/generate.py`. The generator refuses
  an alert without a firing test or with a broken runbook link.
- **Dashboard:** edit `grafana/generate.py` and run it. The UI is read-only on
  purpose (`allowUiUpdates: false`).
- **Check:** `devops/scripts/monitoring-lint.sh` (static, ~10 s) and
  `devops/scripts/monitoring-check.sh` (live, a few minutes). Both run in CI and in the gate.

Why the rule tests are generated rather than hand-written: a promtool test
must repeat each alert's annotations exactly, and the YAML is long and
repetitive (input series, eval times, expected labels). `tests/generate.py` is
about half the size of its output, copies static annotation text from the
rules so the two cannot drift, and refuses an alert that has no firing test or
whose runbook link points at a missing heading. Hand-maintaining the YAML would
lose those checks and double the text to edit, so the generator stays.

## Sending alerts somewhere real

Locally, every alert goes to the `local` receiver, which has no integrations:
alerts are visible in Alertmanager and Grafana and go nowhere else. Keep it as
the default, so a fresh checkout never pages anyone. For a real deployment:

1. Put the secret in a file, not in `alertmanager.yml`: the Slack or generic
   webhook URL, or the SMTP password. Mount it read-only into the container,
   e.g. add `- ./secrets:/etc/alertmanager/secrets:ro` to the `alertmanager`
   volumes in `docker-compose.yml` (and keep `secrets/` out of git).
2. Add a receiver that reads it: `webhook_configs` with `url_file` (PagerDuty,
   Opsgenie, or your own endpoint), `slack_configs` with `api_url_file`, or
   `email_configs` with `auth_password_file`. The commented example at the top
   of `alertmanager/alertmanager.yml` shows all three.
3. Route to it: set `receiver: oncall` on the `severity="critical"` route
   (pages), and optionally the top-level route for warnings (tickets).
4. Run `devops/scripts/monitoring-lint.sh` (amtool validates the config), then
   restart Alertmanager. To test delivery end to end, stop the worker for a
   minute: `FinCoreWorkerDown` should arrive.
