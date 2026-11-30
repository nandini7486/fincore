# 0009: Monitoring and alerting as tested code

- **Status:** Accepted
- **Date:** 2026-11-30
- **Phase:** 8a

## Context

Since Phase 6 the API and worker expose Prometheus metrics, but nothing
collected them, drew them, or told anyone when something went wrong.
Reconciliation, the check that the books balance, only ran when someone
typed `fincorectl reconcile`.

## Decision

1. **Prometheus, Alertmanager and Grafana in Compose** under a `monitoring`
   profile: opt-in, pinned versions (v3.16.0, v0.35.1, 13.3.2), ports bound to
   127.0.0.1, Grafana with a password, no anonymous access and no
   phone-home.
2. **The worker reconciles every `RECONCILE_INTERVAL` (5 min)** and exports
   `fincore_reconcile_*`. "The books do not balance" becomes a **critical
   alert** within minutes. A run that cannot complete keeps the previous
   verdict (an outage is not evidence about the books) and is caught by the
   staleness alert instead.
3. **13 alerts, each with a severity, rendered text and a runbook link.**
   Thresholds come from the measured baseline (`docs/performance`), and every
   alert needs a minimum of traffic or duration so it does not page on noise.
4. **Alert rules are unit-tested** with `promtool test rules`. Tests are
   generated from the rules file, so static annotation text cannot drift, and
   the generator refuses an alert that has no firing test or whose runbook
   link has no heading. The rendered text is asserted exactly: that is what
   the on-call engineer reads.
5. **Inhibition:** while the worker, the API or the database is down, the
   alerts that follow from it are suppressed. One outage, one page.
6. **Dashboards are code.** `grafana/generate.py` writes the JSON, the UI is
   read-only, and CI fails if the committed JSON is stale.
7. **Proven live**, not just started (`monitoring-check.sh`, in CI and the gate):
   - after real traffic, every dashboard query is valid PromQL and the core panels have data;
   - stopping the worker fires `FinCoreWorkerDown` into Alertmanager and resolves on restart;
   - tampering with a balance fires `FinCoreBooksUnbalanced` (critical) into Alertmanager and resolves when corrected.

## Consequences

- Alerts reach Alertmanager but go nowhere else locally. A real receiver
  (Slack, email, PagerDuty) is a config change with a secret mounted from a file.
- Reconciliation runs a REPEATABLE READ snapshot every 5 minutes and writes an
  audit row each time (288 a day). Fine at this size; on a very large ledger
  the interval or method would change.
- The 5 s scrape interval suits a laptop and fast tests. Production would use
  15–30 s and longer `for:` windows.

## Found while building it

- **A 5xx-ratio panel showed "No data" on a healthy system.** With zero 5xx
  responses the numerator has no series, so the ratio was missing instead of
  0. The recording rule now yields 0, and a promtool test pins it.
- **Two alerts linked to a runbook heading that did not exist.** Now a generator check.
- **3 weak rule tests:** two "must not fire on a blip" checks ran after the
  blip had ended, and a low-traffic case was summed with high traffic.
  Rule mutation checks exposed all three; they now check during the event.
