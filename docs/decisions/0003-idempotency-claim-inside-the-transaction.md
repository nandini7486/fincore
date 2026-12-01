# 0003: Claim the Idempotency-Key inside the payment transaction

- **Status:** Accepted
- **Date:** 2026-11-24
- **Phase:** 3a (idempotency)

## Context

Networks fail after the server has done the work, so clients retry; users
double-tap. Without protection, each copy moves money (NFR-01). The client
sends an `Idempotency-Key` (a fresh UUID per logical payment, reused on every
retry). The obvious "if key exists return stored response, else insert key and
process" is a check-then-act race: two copies both see "no key" and both
charge. A test forcing that interleaving double-charged every time.

## Decision

The claim is the first write in the payment transaction (after the lock and
statement timeouts are set):

```sql
INSERT INTO idempotency_records (user_id, key, request_hash) VALUES (...)
ON CONFLICT (user_id, key) DO UPDATE ... WHERE idempotency_records.expires_at <= now()
```

- The primary key `(user_id, key)` makes a second copy's `INSERT` **wait** for
  the first transaction. If it commits, the second **replays** the stored
  status and body with `Idempotent-Replayed: true`; if it rolls back, the
  second proceeds normally.
- The response is saved in the same transaction as the money movement, so
  there is never a stale "in progress" record after a crash.
- The fingerprint is SHA-256 of the operation plus the **parsed** fields, so
  `"5.0"` and `"5.00"` are the same request; a key reused for a different
  request or endpoint is `409 IDEMPOTENCY_KEY_REUSED`.
- Business-rule failures (`422`) are stored and replayed; validation errors
  (`400`) happen before the transaction and are never stored.
- Keys are per user and expire after 24 hours; an expired key is taken over
  atomically by the same `INSERT`. The worker deletes expired keys.

## Trade-offs

- Clients must send a new key per payment and the same key on retries.
- A duplicate waits for the first request instead of failing fast, bounded by
  `lock_timeout` (2 s), then a retryable `503`.
- A retried `422` stays `422` even if money has arrived since; a new attempt
  needs a new key.
- `response_body` is `jsonb`: a replay is the same JSON, possibly with
  different key order or whitespace.
- Concurrency tests must force the interleaving (hold a lock) rather than rely
  on timing: a random-timing test missed the naive bug most of the time.

## Where it lives

`payments.Idempotent` runs the whole sequence: timeouts, then claim, move,
store the response and commit. The HTTP layer passes in a function that turns
the payment into the response it stores and replays, so `payments` never
deals with HTTP status codes or JSON.
