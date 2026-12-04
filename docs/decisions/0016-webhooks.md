# 0016: Webhooks

- **Status:** Accepted
- **Date:** 2026-12-02
- **Phase:** 12a (webhooks)

## Context

A merchant integrating with FinCore wants to be told when money arrives,
without polling. The usual answer (Razorpay, Stripe) is a webhook: FinCore
`POST`s a signed JSON message to a URL the merchant registered.

A webhook means our server makes requests to a URL a user chose. That URL
can point at our own network: the worker shares a network with PostgreSQL,
the API's metrics port and, in the cloud, the instance metadata service
(`169.254.169.254`). This is server-side request forgery (SSRF), and it
shapes most of this design.

## Decision

### Registering

- `POST /api/v1/webhooks` with `{"url": "https://..."}` registers an endpoint
  and returns its **signing secret once** (`whsec_` and 32 random bytes).
  `GET /api/v1/webhooks` lists them, without secrets.
  `DELETE /api/v1/webhooks/{webhookID}` removes one: its pending deliveries
  stop at once.
- At most **5** endpoints per user. Another user's endpoint ID gives `404`,
  as everywhere else (ADR 0001).
- The URL must be `https`, have no user name or password and no fragment,
  and be at most 2,048 characters. A host that is an IP address must be a
  public one; `localhost` is refused.
- Creating and removing are audited (`webhook.create`, `webhook.delete`).
  The secret is never written to a log or the audit log.

### What is sent, and to whom

- A transfer sends `payment.succeeded` to the sender's endpoints
  (`"direction": "debit"`) and the receiver's (`"direction": "credit"`).
  A top-up sends `topup.succeeded` to the receiver's.
- Each message is built for its recipient: payment ID, type, direction, the
  recipient's account, the other account, amount (a decimal string, as in
  the API) and currency. **Never balances.** The outbox event carries both
  parties' balances, and neither party may see the other's.
- Body:

  ```json
  {"id": "<delivery id>", "type": "payment.succeeded",
   "created_at": "2026-12-02T10:00:00Z",
   "data": {"payment_id": "…", "payment_type": "TRANSFER", "direction": "credit",
            "account_id": "…", "counterparty_account_id": "…",
            "amount": "250.00", "currency": "INR"}}
  ```

### Signing

- Header `FinCore-Signature: t=<unix seconds>,v1=<hex>`, where `v1` is
  HMAC-SHA256 with the endpoint's secret over `<t>.<body>`. This is the
  scheme Stripe uses.
- Receivers check the signature with a constant-time comparison and reject a
  `t` more than 5 minutes old. Including `t` in the signed text stops an
  attacker who captured one message from replaying it later.
- `FinCore-Webhook-Id` repeats the body's `id`. A retry sends the same `id`
  and the same body (only `t` changes), so receivers de-duplicate on it.

### Delivering

1. **Fan-out is a transactional outbox handler.** For each outbox event it
   inserts one `webhook_deliveries` row per (endpoint, direction), with the
   body fixed at that moment. `UNIQUE (endpoint_id, event_id, direction)`
   with `ON CONFLICT DO NOTHING` makes a redelivered event harmless (ADR
   0004). It runs in the same savepoint as the in-app notification.
2. **Sending happens outside any transaction.** Holding a database
   transaction open across a 10-second call to someone else's server would
   tie up connections and row locks. A sender **claims** a due delivery
   with `FOR UPDATE SKIP LOCKED`, pushing `next_attempt_at` 60 s ahead (a
   lease) and counting the attempt. It commits, sends, then records the
   result.
   - If the worker dies mid-send, the lease runs out and another sender
     retries. Delivery is **at least once**, hence the `id`.
3. **Success is any `2xx`.** Anything else (other statuses, timeouts,
   refused connections, redirects) is retried with backoff doubling from
   30 s, capped at 1 hour, for **24 hours**. After that the delivery is
   marked `failed`. Several senders run concurrently (4 by default), so one
   slow endpoint does not hold up the others.
4. **The response body is never read beyond 4 KB** and never stored; only
   the status code is kept.

### SSRF defences

- The address is checked **when connecting**, after DNS resolution (a
  `net.Dialer` `Control` hook). Checking the hostname at registration alone
  would be defeated by DNS rebinding: the name resolves to a public address
  when checked, then to `10.0.0.5` when used.
- Refused: loopback, private (`10/8`, `172.16/12`, `192.168/16`, `fc00::/7`),
  link-local (including `169.254.169.254`), CGNAT `100.64/10`, unspecified,
  multicast, `0/8`, benchmarking, documentation, NAT64 and 6to4 ranges.
  IPv4-mapped IPv6 addresses are unwrapped first.
- **Redirects are not followed.** A redirect is a failed attempt, so a
  public URL cannot bounce the request inside.
- **No proxy from the environment** (`HTTP_PROXY` is ignored); TLS 1.2 or
  newer; certificates verified.
- **Local development** needs a receiver inside Docker's private network.
  `WEBHOOK_DEV_HOSTS` (for example `webhook-sink`) names hosts that may be
  reached over plain `http` on a private address. It is a list of exact
  host names, not address ranges, so allowing the test receiver does not
  open PostgreSQL. It is empty unless set.

### Storage and roles

- `webhook_endpoints`: `secret` is stored in plain text, because signing
  needs it (it is a shared key, not a password, so it cannot be hashed). The
  AI service's role cannot read either table.
- `fincore_app` may update only the columns delivery changes: `status`,
  `attempts`, `next_attempt_at`, `last_status_code`, `last_error`,
  `delivered_at`, and an endpoint's `disabled_at`. It cannot change a URL,
  secret or body after creation, and cannot delete either table's rows.

## Trade-offs

- At least once, not exactly once: receivers must de-duplicate. Every
  webhook provider makes the same trade.
- The secret sits in the database in plain text. Encrypting it with a key
  held by the worker would protect database backups; that belongs with the
  secret-manager work listed in the VAPT report's deployment requirements.
- No delivery log in the API yet (added in 12b, below), and no automatic
  disabling of an endpoint that always fails. `failed` deliveries are visible in the database and in
  the `fincore_webhook_deliveries_total` metric.
- Plain `http` endpoints are refused outside development. Some merchants
  test with `http`; they can use a tunnel with TLS.

## Amendment (Phase 12b): operating webhooks

Merchants need to see and fix their deliveries without asking us, and we
need to know when sending itself is broken.

1. **Delivery log.** `GET /api/v1/webhooks/{id}/deliveries?limit=&cursor=`
   lists an endpoint's deliveries, newest first, with the same keyset
   pagination as payment history (ADR 0002). Each shows the event type and
   payment, direction, status, attempts, the last HTTP status and error, and
   when the next attempt is due. Removed endpoints keep their log. Another
   user's endpoint gets `404`.
2. **Resend.** `POST /api/v1/webhooks/{id}/deliveries/{deliveryId}/retry`
   puts a `failed` delivery back in the queue, due now, with a fresh 24-hour
   window (`window_start`). It sends the same `id` and body, so a receiver
   that did get it after all de-duplicates. Only `failed` deliveries of a
   live endpoint can be resent: `409` otherwise. Audited.
3. **Secret rotation.** `POST /api/v1/webhooks/{id}/rotate-secret` returns a
   new secret, once. For 24 hours every message carries two signatures,
   `v1=<new>,v1=<old>`, so the receiver can switch over without dropping
   messages. Rotating again within the 24 hours drops the oldest secret at
   once. The endpoint row is locked, so concurrent rotations cannot lose a
   secret. Audited, without either secret.
4. **Alerts.**
   - `FinCoreWebhooksStuck`: a delivery due more than 2 minutes ago and not
     yet attempted. That means the senders are not running, whatever the
     receivers do. Critical.
   - `FinCoreWebhookErrorsHigh`: more than half of attempts failing for
     30 minutes, with at least some traffic. One merchant's broken receiver
     cannot cause it; most receivers failing at once points at our side
     (egress, DNS, TLS). Warning.
   Receivers that are down are the merchant's problem. They show in the
   delivery log, not in our pager.
5. **Dashboard.** A "Webhooks" panel:
   - add an endpoint (the secret is shown once, with a copy button)
   - remove an endpoint, or rotate its secret
   - read each endpoint's deliveries, and resend a failed one

Still not done: automatically disabling an endpoint that only ever fails.
Its deliveries give up after 24 hours each and cost one attempt per
backoff step, which the senders absorb.
