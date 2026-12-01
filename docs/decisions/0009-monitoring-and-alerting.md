# 0009: Monitoring and alerting as tested code

- **Status:** Accepted
- **Date:** 2026-11-30
- **Phase:** 8a

## Context

Since Phase 6 the API and worker expose Prometheus metrics, but nothing
collected them, drew them, or told anyone when something went wrong.
Reconciliation only ran when someone typed `fincorectl reconcile`.

## Decision

1. **Prometheus, Alertmanager and Grafana in Compose** under an opt-in
   `monitoring` profile: pinned versions, ports bound to 127.0.0.1, Grafana
   with a password, no anonymous access, nothing downloaded at runtime.
2. **The worker reconciles every `RECONCILE_INTERVAL` (5 min)** and exports
   `fincore_reconcile_*`. Unbalanced books are a **critical alert** within
   minutes. A run that cannot complete keeps the previous verdict (an outage
   is not evidence about the books) and trips the staleness alert instead.
3. **Every alert has a severity, rendered text and a runbook link.**
   Thresholds come from the measured baseline (`docs/performance`), and each
   needs a minimum of traffic or duration so it does not page on noise.
4. **Alert rules are unit-tested** with `promtool test rules`. The tests are
   generated from the rules file, so static annotation text cannot drift, and
   the generator refuses an alert without a firing test or with a runbook link
   to a missing heading.
5. **Inhibition:** while the worker, the API or the database is down, the
   alerts that follow from it are suppressed. One outage, one page.
6. **Dashboards are code.** `grafana/generate.py` writes the JSON, the UI is
   read-only, and CI fails if the committed JSON is stale.
7. **Proven live** by `monitoring-check.sh`: every dashboard query is valid
   against real traffic, and stopping the worker or tampering with a balance
   fires the real alert into Alertmanager and resolves it.
8. **A zero-error ratio is 0, not "no data"**: with no 5xx the numerator has no
   series, so recording rules fall back to 0 explicitly.

## Trade-offs

- Alerts reach Alertmanager but go nowhere else locally. A real receiver is a
  config change with its secret mounted from a file
  ([devops/monitoring/README.md](../../devops/monitoring/README.md)).
- Reconciliation takes a REPEATABLE READ snapshot and writes an audit row every
  5 minutes (288 a day). Fine at this size; a very large ledger would need a
  different interval or method.
- The 5 s scrape interval suits a laptop and fast tests; production would use
  15–30 s and longer `for:` windows.
