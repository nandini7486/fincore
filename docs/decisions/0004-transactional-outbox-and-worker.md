# 0004: Transactional outbox with an at-least-once worker

- **Status:** Accepted
- **Date:** 2026-11-24
- **Phase:** 5 (outbox, worker, notifications)

## Context

When money moves, other things must follow: today an in-app notification,
later webhooks, emails and the AI service. Doing them inside the request is a
**dual write**: the payment commits and the process dies before notifying
(notification lost), or the notification goes out and the payment rolls back
(it announced money that never moved).

## Decision

1. **The event is written in the payment's transaction.** A successful transfer
   or top-up inserts `payment.succeeded` / `topup.succeeded` into
   `outbox_events` with the balances and ledger. The event exists if and only
   if the money moved.
2. **A separate worker delivers events** (`cmd/worker`), claiming one at a time
   with `SELECT … FOR UPDATE SKIP LOCKED`, so any number of workers can run.
3. **Handler writes and `processed_at` commit together.** If the worker dies
   mid-way, both roll back and the event is picked up again.
4. **Failures are isolated and retried.** The handler runs in a savepoint; on
   error, panic or unknown type its writes are undone and `attempts`,
   `last_error`, `next_attempt_at` recorded. Backoff doubles from 1 s, capped
   at 5 minutes. A bad event never blocks the ones behind it.
5. **Handlers must be idempotent** (delivery is at-least-once). Notifications
   rely on `UNIQUE (event_id)` with `ON CONFLICT DO NOTHING`.
6. The same worker deletes expired idempotency keys in batches (`SKIP LOCKED`).

## Trade-offs

- Notifications are eventually consistent: about one poll interval (1 s) after
  the payment.
- The payment path never depends on consumers: a broken consumer delays
  notifications, it cannot fail a payment.
- No dead-letter state: a permanently failing event retries every 5 minutes,
  visible through `attempts`, `last_error` and the `FinCoreOutboxFailingEvents`
  alert.
- Processed events are kept as history; pruning them is future work.
