# 0012: Seeded synthetic payment history, and account profiles

- **Status:** Accepted
- **Date:** 2026-11-30
- **Phase:** 9b

## Context

The AI service starts from synthetic payment data: anomaly detection needs
months of history with known anomalies to build and score detectors. The data must look like FinCore's own: it must reconcile, respect
every database constraint, and fail payments for the same reasons the payment
path does. It must also never mix with real customers' money.

## Decision

1. **A Go generator** (`internal/synthetic`, `fincorectl seed synthetic`), next
   to the payment rules and reconciliation it must agree with.
2. **Pure and deterministic.** `Generate(Config)` is a seeded simulation (PCG):
   - The same seed and flags give the same plan byte for byte.
   - A SHA-256 digest of the plan is printed, written to the audit record and
     pinned by a golden test.
   - Moving `-end` by whole days moves every timestamp and changes nothing else.
3. **Behaviour:**
   - Users have personas: regular, salaried (monthly top-ups), merchant (popular receiver) and dormant.
   - Each user has one account. Users join over time and pay their contacts more than strangers.
   - Activity follows the IST daytime; 2% of ordinary payments happen at night, so night alone is not an anomaly.
   - Amounts are log-normal, mostly whole rupees, and capped at `money.MaxAmount`.
   - Some transfers send exactly the whole balance, so the funds rule's boundary is always exercised.
   - A few accounts are frozen mid-history. Their owners keep paying as before, and others keep paying and topping them up, so `ACCOUNT_INACTIVE` arises on the sender, the receiver and top-ups.
4. **Rules are applied in time order**, in the order of package `payments`:
   - `ACCOUNT_INACTIVE` first, then `INSUFFICIENT_FUNDS`; the treasury may go negative.
   - Failures therefore arise rather than being sprinkled in.
5. **Anomalies with ground truth** (`-labels FILE`, never in the database):
   - `large_amount`, `burst`, `rapid_drain`, `odd_hour` (01:00–04:00 IST) and `failure_storm`.
   - Each labelled payment provably has its property (tested). "New payee" means never paid successfully before, not merely outside the sender's capped contact list.
6. **Loading (`Write`):**
   - Only into an **empty** database (no users, user accounts or payments), under an advisory lock.
   - In **one transaction**, as the API's least-privilege login (it needs only INSERT and UPDATE), bulk-loaded with COPY.
   - Reconciliation runs **inside** that transaction; if the books do not balance, nothing is committed.
   - No outbox events (no months of stale notifications).
   - One `synthetic.seed` audit record (config, digest) instead of one per payment.
   - Synthetic users use the reserved `.invalid` domain, have no password, and nobody knows a token for them.
   - Timestamps in the future are refused.
7. **Account profile** (AI service, `GET /v1/analytics/accounts/{id}`, admin only):
   - For each direction:
     - attempts, successes, failures and failure reasons
     - the moved total
     - the exact median, p95 and max (`percentile_disc`, real payment amounts)
     - the number of counterparties
   - Overall:
     - new counterparties (never paid successfully, in either direction, before the window)
     - active days, first and last payment, net flow
     - sends by UTC hour
   - These are the features anomaly detection starts from. IDs must be canonical lowercase UUIDs: one spelling per account.

## Trade-offs

- **One copy of the rules.** The generator decides every payment with
  `payments.Check`, the same function the live payment path uses.
  - **Loading** is still a bulk load rather than a replay through
    `CreateTransfer`. That would need a back-dating option in the live money
    path, an extra audit row and outbox event for every payment, and UPDATE
    on `accounts.status` for the app login, which migration 13 removed.
  - **A differential test** still replays a plan through the real
    `CreateTransfer`/`CreateTopUp` with the same freezes; every outcome and
    final balance must match.
- The golden digest means any change to the generator changes every seed's
  data. That is deliberate: experiments must say which generator they used.
  Update the golden value only on purpose.

## Tests

- **Go, pure:**
  - validation (10 bad configs)
  - determinism, golden digest, shift invariance
  - an independent rule oracle over 8 seeds and sizes (2 users × 1 day up to 600 users, 400 days, odd end times)
  - realism: failure rate, both reasons, daytime, popular receivers
  - truthful labels; exact-balance transfers
- **Go, database:**
  - the load lands exactly as planned (balances, statuses, microsecond timestamps, the treasury), with no outbox events, one audit record, no passwords, and visible through the AI views
  - refused into a non-empty database, writing nothing
  - 4 concurrent loads: exactly one wins
  - 3 kinds of corrupted plan are rolled back, after which the database still loads
  - future history refused; real payments work on top of the load
  - the differential replay (all rules: frozen sender, frozen receiver, top-up to a frozen account, insufficient funds)
- **CLI:** 8 refused flag sets; `-dry-run` never connects; the labels file matches the plan; a second load is refused.
- **Python:**
  - the real CLI loads a database
  - every profile field equals an independent Python computation for 15+ accounts over 4 windows, and over windows whose edges sit exactly on payments
  - each injected anomaly is visible in its account's profile
  - malformed IDs (9) and an upper-case real ID refused; admin only
- **Mutation checks (34 of 34 caught):**
  - generator and loader: 17 of 17
  - profile: 17 of 17
  - Three test gaps were found and closed:
    - An off-by-one in the funds rule (`<=`) went unnoticed: no payment ever spent exactly the balance. The generator now does, sometimes.
    - Three window-edge mutations went unnoticed: random microsecond timestamps never sat on an edge.
    - The malformed-ID test accepted `404` as well as `400`, which hid a case-insensitive ID check.
- **`ai-check.sh`:**
  - loads through the image's `fincorectl` as the app login
  - reconciles; a second load exits 2
  - the AI service profiles a synthetic account and a real Go-made failed payment

## Found while building it

- The rule oracle caught a generator bug on its first run: an occasional top-up
  could be dated earlier in the day than the account it funded.
- **Review:**
  - Up to 22 burst payments per seed went to a payee the sender had already
    paid, because "new" was checked against the capped contact list. Fixed and
    tested.
  - No ordinary payment ever happened at night, which made the odd-hour labels
    trivially separable.
  - Both changes moved the golden digest.
- **Simplification:** the generator was cut to what serves the anomaly
  evaluation, the rule coverage and the differential test. Removed: second
  accounts (8% of users), a weekly sine on activity (no feature uses the day
  of the week), extra retries by frozen accounts (their ordinary payments
  already fail), and amount closures (now a plain `share` of the sender's
  balance). Kept: sweeps that spend exactly the balance, because without them
  an off-by-one in the funds rule goes unnoticed. The golden digest moved; the
  anomaly measurements in ADR 0013 were re-run.
