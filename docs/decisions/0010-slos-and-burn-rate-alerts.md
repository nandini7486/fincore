# 0010: SLOs and multi-window burn-rate alerts

- **Status:** Accepted
- **Date:** 2026-11-30
- **Phase:** 8b

## Context

[ADR 0009](0009-monitoring-and-alerting.md)'s alerts are thresholds ("5xx above
1% for 5 minutes"). They answer "is something wrong right now?", not "are we
keeping our promise to users?". A steady 0.5% error rate never trips a 1%
threshold, yet breaks a 99.9% availability promise within days.

## Decision

Two SLOs, defined once in `devops/monitoring/prometheus/slo/generate.py`,
judged over 30 days on API traffic (`route=~"/api/v1/.+"`; health checks are
not users):

| SLO | Objective | Error budget |
|---|---|---|
| Availability: requests that do not fail with 5xx | 99.9% | 0.1%, about 43 min of total outage a month |
| Latency: requests answered within 100 ms | 99% | 1% (measured p99 is about 3 ms) |

The generator writes the error ratios, the budget remaining, and two alerts
per SLO, following the Google SRE workbook (multi-window, multi-burn-rate):

| Alert | Severity | Fires when | Budget gone in |
|---|---|---|---|
| …BudgetBurnFast | critical (page) | burn ≥ 14.4× over 1 h **and** 5 min, or ≥ 6× over 6 h **and** 30 min | about 2 / 5 days |
| …BudgetBurnSlow | warning (ticket) | burn ≥ 3× over 1 day **and** 2 h, or ≥ 1× over 3 days **and** 6 h | about 10 / 30 days |

- The **long window** shows the burn is significant; the **short window**
  stops the alert soon after the problem stops.
- **Traffic floor:** more than 0.05 req/s over the last hour, so three failures
  in four requests is not an outage.
- A fast burn inhibits the slow one for the same SLO: one page, not two.
- No traffic at all yields "no data": an SLO over zero requests is undefined.

## Trade-offs

- The SLO is the promise; the 0009 thresholds stay as faster, more specific
  signals of *why* the budget is burning.
- 30-day windows need 30 days of data. Local retention is 15 days, so locally
  "30 days" means "as much as is kept"; production needs 30d+ retention.
- Objectives are a starting point from the measured baseline, not a contract.
  Change them in the generator and the rules, tests and dashboard follow.
- Each burn-rate pair must be tested in isolation: when every test scenario
  fired both pairs, breaking one pair went unnoticed.
