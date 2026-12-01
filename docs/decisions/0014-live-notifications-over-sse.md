# 0014: Live notifications over Server-Sent Events

- **Status:** Accepted
- **Date:** 2026-12-01
- **Phase:** 11a

## Context

The dashboard (Phase 11b) should show "You received ₹2,000.00 from Alice" the
moment it happens, without polling. Notifications are already written by the
worker from the transactional outbox (ADR 0004), so the question is only how
a committed notification reaches an open browser.

## Decision

1. **`GET /api/v1/notifications/stream`**: Server-Sent Events over the
   ordinary authenticated API. It is one-way, plain HTTP and reconnects by
   itself. WebSockets would add a second protocol for traffic that only
   flows one way.
2. **PostgreSQL LISTEN/NOTIFY as the wake-up, the table as the truth.**
   - The worker runs `pg_notify('fincore_notifications', user_id)` in the
     transaction that inserts the notification, so the signal is delivered
     only on commit.
   - Each API instance holds one LISTEN connection and wakes that user's
     streams.
   - A wake-up only means "read again": each stream reads its user's
     notifications from the table. A lost or merged signal costs latency,
     never a notification.
   - A heartbeat every 15 s re-reads as well, and so does every reconnect
     of the listener.
   - No new infrastructure: no broker, no Redis.
3. **Ordering without loss.**
   - A notification is stamped when its transaction starts but becomes
     visible at commit, so with several workers one can commit after a newer
     one was already streamed.
   - Each read therefore looks back one minute and skips IDs this stream has
     already sent.
   - Delivery is **at least once**. Each event's `id` is a cursor, so a
     reconnecting client sends `Last-Event-ID` and gets what it missed,
     possibly again; clients drop duplicates by `notification_id`.
4. **Authentication is re-checked on every heartbeat.**
   - When the token expires or is revoked (logout-all, password change), the
     stream sends `event: end` with `reauthenticate` and closes.
   - The client reconnects with a fresh token.
   - Tokens travel in the `Authorization` header, never in the URL, which
     ends up in logs. Browsers therefore read the stream with `fetch`, not
     `EventSource`.
5. **Bounded.**
   - At most 5 streams per user and 1,000 per API instance (`429` / `503`).
   - Each write has its own 10 s deadline, in place of the server's
     30 s WriteTimeout.
   - Shutdown ends every stream with `event: end` and the reason `shutdown`.
6. **Observability.**
   - `fincore_notification_streams` counts open streams.
   - The stream route is left out of the latency histogram, because its
     duration is time connected, not latency.

## Trade-offs

- **LISTEN holds one extra connection per API instance.** Notifications
  carry only a user ID, well under NOTIFY's 8 KB limit.
- **Every open stream costs two small queries per heartbeat** (re-read and
  re-auth). At the 1,000-stream limit that is about 130 queries a second.
  A larger system would fan out from a broker instead.
- **At-least-once delivery shifts de-duplication to the client.** That is
  normal for SSE, and the ID makes it trivial.
