# 0013: Anomaly detection with an Isolation Forest, explained by rules

- **Status:** Accepted (revised after the Phase 10 review)
- **Date:** 2026-12-01
- **Phase:** 10

## Context

Phase 10 is FinCore's first ML capability (Blueprint §9). The output is
**advisory**: it ranks transfers for a person to review and never approves,
blocks or reverses anything. There are no real fraud labels, so the model is
unsupervised. It is evaluated against the labels of the synthetic history
(ADR 0012).

## Decision

1. **`GET /v1/analytics/anomalies?from=&to=&limit=`** (AI service, admin only).
   - It returns transfers in `[from, to)`, ranked, with features and reasons in words.
   - The default window is 7 days and the maximum 92. `limit` is 1–500.
2. **Features come from history before each payment** (a 30-day lookback before `from`):
   - the amount against the sender's median
   - a large amount to a payee never paid successfully
   - transfers, failed attempts and new payees in the last 10 minutes
   - a night payment (00:00–05:00 IST) by a sender who rarely paid at night on *earlier* days
   - successful transfers received in the last 3 hours
3. **Model:** scikit-learn `IsolationForest`.
   - 200 trees, 4096 rows per tree, `random_state=0`, and counts enter as `log(1 + n)`.
   - It is fitted per request on the window, so scores rank within a request; they are not stored verdicts.
4. **Reasons are deterministic rules** over the same features, such as "12
   transfers by the sender within 10 minutes". The model ranks; the reasons are checkable facts.
5. **Bounded:**
   - A window with more than 100,000 rows (lookback included) is refused with
     `400`, never silently truncated.
   - Only one ranking runs at a time; a second gets `503 BUSY`.
   - The database connection goes back to the pool before scoring starts.
6. **Audit:** recording AI output shown to a user is the dashboard's job (ADR 0011).

## Why a forest and not plain rules

The review asked whether ranking by the rules alone would be simpler and
just as good. Measured on four generated histories (P@k uses *k* = number of
labels; an incident is one kind on one account, found if any of its payments
is in the top *k*):

| History (seed, users, days) | Forest P@k / AP | Rules P@k / AP | Incidents: forest / rules |
|---|---|---|---|
| 42, 120, 60 (test fixture) | 0.70 / 0.76 | 0.73 / 0.78 | 10/10 / 8/10 |
| 42, 200, 120 | 0.73 / 0.74 | 0.68 / 0.62 | 15/20 / 17/20 |
| 7, 300, 90 | 0.67 / 0.74 | 0.66 / 0.64 | 26/30 / 25/30 |
| 1234, 120, 60 | 0.67 / 0.67 | 0.64 / 0.64 | 9/10 / 8/10 |

The two are close.
- **The rules miss a whole kind:** a single night payment fires one rule and
  ranks below bigger multi-rule payments, so odd-hour incidents are almost never found.
- **The forest weighs combinations** without hand-tuned weights.

The forest stays, at the cost of a bigger image (about 500 MB with NumPy, SciPy
and scikit-learn). If that cost matters more than odd-hour recall, a scored
rule list is the fallback.

## How much these numbers are worth

The generator plants the anomalies, and the features were designed knowing
it. That makes this a **self-consistency check, not evidence of fraud
detection**.

Two review findings made it more honest:
- **Ordinary users never paid at night,** so "night" alone was a perfect
  signal. Now 2% of ordinary payments happen at night (ADR 0012), and
  precision fell from about 0.75 to about 0.70.
- **Night history counted the current night,** so the first odd-hour payment
  hid the rest. It now counts earlier days only.

A real system would train offline on chargeback and fraud labels, persist
scores with the model version, and monitor drift.

## Known limits

- **Inbound payments of a rapid drain are rarely found.** When they arrive,
  nothing shows a drain is coming. The drain itself is found.
- **Most top-ranked "false positives" are whole-balance transfers to a new
  payee.** A reviewer should see these anyway.
- **Large one-off payments compete with them.** Recall varies by seed, from 0
  to 100% of `large_amount` incidents.

## Tests

- **Features:** each one tested on hand-made sequences at its exact edges, with no look-ahead.
- **Model:**
  - determinism
  - reason texts
  - a quality floor on the test fixture (P@k and AP ≥ 0.65, every kind and ≥ 90% of incidents found)
- **Endpoint:**
  - window edges and invalid parameters
  - admin only
  - the row cap refuses rather than truncating
  - one ranking at a time, with no connection held while scoring
- **`ai-check.sh`** runs it inside the real image.
