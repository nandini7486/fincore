# 0013: Anomaly detection with an Isolation Forest, explained by rules

- **Status:** Accepted
- **Date:** 2026-12-01
- **Phase:** 10

## Context

Phase 10 is FinCore's first ML capability (Blueprint §9: "flag unusual
transaction patterns, e.g. Isolation Forest"). The output is **advisory**:
it ranks transfers for a person to review and never approves, blocks or
reverses anything. Real fraud labels do not exist, so the model must be
unsupervised. It is evaluated against the ground-truth labels of the Phase 9b
synthetic history (ADR 0012).

## Decision

1. **`GET /v1/analytics/anomalies?from=&to=&limit=`** (AI service, admin only).
   - It returns transfers in `[from, to)` ranked by anomaly score.
   - Each comes with the features behind the score and the reasons in words.
   - Default window 7 days, at most 92; `limit` 1–500 (ASCII digits only).
2. **Features are computed from history *before* each payment** (no
   look-ahead), from a 30-day lookback plus the window:
   - amount against the sender's median (after 5 earlier transfers)
   - a large amount to a never-paid payee
   - transfers, failed attempts and new payees in the last 10 minutes
   - a night payment (00:00–05:00 IST) by a sender who rarely pays at night
   - successful transfers received in the last 3 hours
3. **Model:** scikit-learn `IsolationForest`, 200 trees, **4096 rows per tree**, `random_state=0`.
   - It is fitted on the window being scored, and the result is deterministic.
   - Counts enter as `log(1 + n)`.
4. **Explanations are deterministic rules** over the same features, such as
   "12 transfers by the sender within 10 minutes" or "amount 32000.00 is 32x
   the sender's median (1000.00)". The model ranks; the reasons are checkable facts.
5. **Bounded:** a window whose rows exceed a cap (500,000 by default) is
   refused with `400`, never silently truncated (a truncated window would be scored wrongly).
6. **Audit:** as in ADR 0011, recording AI output *shown to a user* is the
   job of the component that shows it (the Phase 11 dashboard).

## What the measurements decided

Measured on seed 42 (200 users, 120 days, 176 labels). P@k is the precision
of the top *k* = number of labels. An incident is one (kind, account) and
counts as found if any of its payments is in the top *k*.

| Variant | P@k | Incidents found |
|---|---|---|
| 8 features, default 256 rows per tree | 0.64 | 13/20 (odd hour 0/4, large amount 1/4) |
| Without the noisy `drain_ratio`, log counts | 0.73 | 13/20 |
| …and 4096 rows per tree | 0.80 | 16/20 (odd hour 4/4, large amount 0/4) |
| …and `large_to_new` (final) | 0.74–0.77 over 5 forest seeds | 17/20 (large amount 1/4) |

- **Why 4096 rows per tree.** With 256, most trees never see a night
  payment, so they cannot split on that feature, and odd-hour anomalies were
  never found (0/4).
- **Why `drain_ratio` is not a model input.** Alone it is noise: it hit its
  cap for many ordinary payments. It stays as an explanation.
- **Generalisation** (final model, data not used while choosing it):

  | Data | P@k | Incidents |
  |---|---|---|
  | seed 7, 300 users, 90 days | 0.77 | 29/30 |
  | seed 1234, 120 users, 60 days | 0.72 | 10/10 |
  | seed 42, 120 users, 60 days (the test fixture) | 0.73 | 10/10 |

  Labels are about 1% of transfers, so chance precision is about 0.01.

## Known limits (stated, not hidden)

- **Inbound payments of a rapid drain are not found** (payment recall about 0.25). At
  the moment they are paid, nothing yet shows a drain is coming; finding
  them needs hindsight. The drain transfer itself is found, and with it the incident.
- **Most remaining "false positives" are themselves suspicious:** transfers of the
  whole balance, 40–260× the sender's median, to a never-paid payee. The
  generator produces these as ordinary behaviour without labelling them. A
  reviewer should see them, so they were not tuned away and the data was not changed to
  flatter the model.
- **Large one-off payments compete with those.** At seed 42 / 200 users only 1 of 4
  `large_amount` incidents was in the top *k*; on other seeds 5/6 and 2/2.
- **The model is refitted per request on the window.** That is fine at this scale
  (15,000 transfers in under a second). A persisted model, drift checks and
  feedback from reviewers are later work.
- **The AI image grew to about 500 MB** (NumPy, SciPy, scikit-learn).

## Tests

- **Features, one by one** on hand-made sequences:
  - the exact 10-minute and 3-hour edges
  - payees known only after a successful payment
  - the night rule, for a habitual night sender and without history
  - top-ups ignored
  - no look-ahead, both in pure code and on the database
- **Model:** determinism; a burst outranks 600 ordinary payments with the right reasons; exact reason texts.
- **Evaluation metrics** computed by hand.
- **Against ground truth** (seed 42 fixture): P@k ≥ 0.65, AP ≥ 0.65, every kind found, ≥ 90% of incidents, more than 20× chance.
- **Endpoint:**
  - deterministic; sorted; exact shape
  - window edges exactly on payments
  - 11 invalid parameter sets, a repeated `limit`, admin only
  - the row cap refuses rather than truncating
- **Mutation checks: 18 of 18 caught**, including look-ahead, edges, the subsample size, the noisy feature, truncation, Unicode digits and the admin check. The first run missed an inclusive `to`, because no test window ended on a payment; one now does.
- **`ai-check.sh`:** the endpoint ranks the synthetic history inside the real image, the top flags carry reasons, and it is admin only.
