# 0010: SLOs and multi-window burn-rate alerts

- **Status:** Accepted
- **Date:** 2026-11-30
- **Phase:** 8b

## Context

8a's alerts are thresholds: "5xx above 1% for 5 minutes", "p99 above
250 ms". They answer "is something wrong right now?", not "are we keeping
our promise to users?". A steady 0.5% error rate never trips a 1% threshold,
yet it breaks a 99.9% availability promise within days.

## Decision

Two SLOs, defined once in `devops/monitoring/prometheus/slo/generate.py`,
judged over 30 days on API traffic (`route=~"/api/v1/.+"`; health checks
are not users):

| SLO | Objective | Error budget |
|---|---|---|
| Availability: requests that do not fail with 5xx | 99.9% | 0.1%, about 43 min of total outage a month |
| Latency: requests answered within 100 ms | 99% | 1% (measured p99 is about 3 ms) |

The generator writes the error ratio over 8 windows (5 min to 30 days), the
objective, the budget remaining, and two alerts per SLO, following the Google
SRE workbook (ch. 5, multi-window multi-burn-rate):

| Alert | Severity | Fires when | Budget gone in |
|---|---|---|---|
| …BudgetBurnFast | critical (page) | burn ≥ 14.4× over 1 h **and** 5 min, or ≥ 6× over 6 h **and** 30 min | about 2 days / 5 days |
| …BudgetBurnSlow | warning (ticket) | burn ≥ 3× over 1 day **and** 2 h, or ≥ 1× over 3 days **and** 6 h | about 10 days / 30 days |

- The **long window** shows the burn is significant; the **short window**
  stops the alert soon after the problem stops (tested: it is quiet 30 minutes
  after the errors end).
- **Traffic floor:** more than 0.05 req/s over the last hour. Three failures
  in four requests is not an outage.
- **Inhibition:** a fast burn suppresses the slow one for the same SLO, so one page, not two.
- Zero 5xx yields an error ratio of 0, not "missing". **No traffic at all
  yields "no data"**: an SLO over zero requests is undefined, which is honest.

## Consequences

- The SLO is the promise; the 8a thresholds stay as faster, more specific
  signals of *why* the budget is burning. The runbook links them.
- 30-day windows need 30 days of Prometheus data. Local retention is 15 days,
  so locally "30 days" means "as much data as is kept". Production needs 30d+
  retention for exact budgets.
- Objectives are a starting point from the measured baseline, not a
  contract. Change them in one place (the generator), and the rules, tests and
  dashboard follow.

## Tests

- **promtool** (generated, 32 groups, 17 alerts):
  - **every burn-rate pair isolated** in its own scenario, so that pair alone fires:
    - a sudden 10% burst after 6 healthy hours (14.4×)
    - a steady 1% for 6 h (6×)
    - a steady 0.2% (1×)
    - 0.4% after two days of 20× busier clean traffic (3×), with an assertion
      that the 3-day ratio is below the 1× threshold
  - a slow leak raises the ticket but never the page; the page stops 30 min
    after the errors stop
  - no paging on tiny traffic; `/readyz` 503s are ignored
  - exact budget arithmetic: 0.05% errors → 0.5 left; no errors → 1
- **Mutation checks, 14 of 14 caught:** each burn factor, swapped windows,
  removed short windows, removed traffic floor, health checks counted, the
  objective, the latency threshold, the zero-error fix, the budget formula.
  Two survived at first: every scenario fired both pairs of an alert, so
  breaking one pair went unnoticed. The isolated scenarios fixed that.
- **Live** (`monitoring-check.sh`): SLO rules load, the SLO dashboard is
  provisioned and every query is valid, and healthy traffic leaves 100% of
  the availability budget.
