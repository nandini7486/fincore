# 0018: Payment events on NATS JetStream, and live scoring

- **Status:** Accepted
- **Date:** 2026-12-04
- **Phase:** 13b (NATS)

## Context

The outbox (ADR 0004) delivers each event to handlers inside the worker:
notifications, webhooks, email. All of them are Go code in one process.
The AI service (ADR 0011, 0013) is a second service that wants the same
events: today it only sees payments when an admin asks for a ranking.

The blueprint's rule was to add a broker "only if several services consume
the same events". With the AI service that is now true: scoring each
payment as it happens needs the payment stream in another process, in
another language.

## Decision

### Publishing

1. **The outbox again.** A handler for `payment.succeeded` and
   `topup.succeeded` inserts one `stream_messages` row per event, in the
   outbox transaction, with the subject and payload fixed. Publishers send
   rows to NATS outside any transaction (`FOR UPDATE SKIP LOCKED`, 30 s
   lease), then mark them published. NATS never sits inside a database
   transaction, and the other handlers do not depend on NATS being up.
2. **At least once, deduplicated.** Each message carries the outbox event ID
   as `Nats-Msg-Id`; the stream drops a repeat within its 10-minute
   duplicate window (longer than the lease). Consumers must still be
   idempotent. Order is not guaranteed.
3. **Never given up.** A failed publish is retried with backoff from 1 s,
   capped at 1 minute, for as long as it takes: a gap in a record of
   payments would go unnoticed. While NATS is down, publishes fail at once
   and wait in the database, not in the client's memory.
4. **What is published** is a versioned envelope (`schema: 1`) with the
   event ID, type, time, and the payment exactly as the outbox recorded it.
   No names, emails or balances. The handler decodes the outbox payload
   strictly and refuses (the event fails, visibly) anything that does not
   match its type.
5. **The stream** `FINCORE_EVENTS` (`fincore.events.>`, file storage) keeps
   7 days or 256 MiB, whichever comes first. The worker creates it, and the
   AI service's consumer, at startup and again if either disappears.
6. `NATS_URL` empty turns publishing off; nothing else changes.

### Live scoring (the consumer)

- The AI service reads `fincore.events.payment.succeeded` through a
  durable pull consumer, `ai-scorer` (explicit acks, 30 s ack wait).
- **The message is a pointer, not the truth.** The payment is read again
  from the database (the AI service's read-only views); a message that does
  not match it, or names no successful transfer, is refused for good
  (`term`).
- Each payment is checked against the sender's last 30 days with the
  **same rules** that explain the anomaly ranking (ADR 0013). A test proves
  that reading only the sender's own payments gives exactly the reasons the
  rules give over everyone's. The forest is not used: it ranks a whole
  window and has no meaning for one payment.
- A flagged payment is logged, counted, and kept in a list of the last 200
  for admins (`GET /v1/analytics/live`). Nothing is stored and nothing is
  blocked: the service stays read-only and advisory.
- Database trouble: `nak` with a 5 s delay; an unexpected error: 30 s. A
  payment seen before (a redelivery) is acknowledged without rescoring.

### Security

- **Two NATS accounts.** `EVENTS` holds the stream; its only user,
  `worker`, may publish payment events and create the stream and
  `ai-scorer`, and nothing else (it cannot read payments back). `AI` has no
  stream; its only user, `ai`, may fetch from and acknowledge `ai-scorer`,
  imported from `EVENTS`, and nothing else. Anyone else is refused.
- One account with subject permissions was not enough: testing found that
  the `ai` user could send a pull request whose reply subject is inside the
  stream, making NATS write into it. Across accounts the reply subject is
  mapped and cannot reach the stream. The test that found it stays.
- The worker creates `ai-scorer`, so the AI service cannot change what it
  receives or where NATS sends it.
- Each user reads replies under its own prefix (`_INBOX_worker`,
  `_INBOX_ai`), so neither can read the other's.
- NATS is not published to the host. Credentials are passed as
  `NATS_USER`/`NATS_PASSWORD`, never in the URL, so they cannot reach a log.
- `max_payload` 256 KB; messages over 64 KB are refused by the stream and by
  the consumer.

### Monitoring

- Worker: `fincore_stream_publish_total{result}`, publish latency,
  `fincore_stream_pending_messages`, `fincore_stream_oldest_pending_seconds`,
  `fincore_stream_connected`.
- AI service: `fincore_ai_live_events_total{result}` (clean, flagged,
  duplicate, invalid, error), `fincore_ai_live_pending_events`,
  `fincore_ai_live_connected`.
- Alerts (warning): `FinCoreStreamLagging` (an event waiting over 5 minutes,
  for 5 minutes), `FinCoreLiveScoringDown` (disconnected for 10 minutes),
  `FinCoreLiveScoringBehind` (over 500 waiting for 15 minutes).
- A Grafana "Payment events (NATS)" row.

## Trade-offs

- A second outbox table, not publishing from the outbox handler directly:
  one extra write per payment, in exchange for NATS never blocking
  notifications, webhooks or email, and never holding a transaction open.
- One NATS server, one replica. Losing its volume loses at most the
  retained week of events, which the database still has; consumers would
  need a replay tool to rebuild from `stream_messages`. A cluster of three
  is the production answer and is out of scope for a free deployment.
- The flagged list is per process and in memory: an admin view, not a
  record. Persisting verdicts would need a writable table for the AI
  service, which ADR 0011 rules out.
- Plain-text NATS on Docker's private network. Across hosts it would need
  TLS (`tls://` is accepted by both clients).
