# 0006: Rate limiting

- **Status:** Accepted
- **Date:** 2026-11-29
- **Phase:** 7a

## Context

V1 wrote one `auth.failure` row to the append-only audit log for every request
with a missing or invalid token, so anyone could grow it without limit.
Nothing limited how fast one user could call the API or move money.

## Decision

Three in-memory, bounded token-bucket limiters (`internal/ratelimit`):

| Limit | Key | Default | Applies to | Over the limit |
|---|---|---|---|---|
| Auth failures | client IP | 10/min, burst 20 | missing or invalid tokens | `429`, **not audited** |
| Per user | user ID | 50/s, burst 100 | every authenticated request | `429` |
| Money writes | user ID | 10/s, burst 20 | `POST /payments`, `POST /accounts/{id}/topups` | `429` |

1. **Failures are limited, not IPs.** A valid token is never refused because
   its IP sent bad ones, so users behind one NAT are not locked out.
2. **Refusals are not audited** (the point of the first limit); they are
   counted in `fincore_rate_limited_total{limit}`.
3. **Limits run before the handler**, so a refused payment never claims its
   `Idempotency-Key`.
4. **Memory is bounded** at `RATE_LIMIT_MAX_KEYS` (100,000) buckets per
   limiter, evicting the least recently *used*, so cycling IPs cannot reset a
   busy client's bucket.
5. Every value is configurable (`RATE_LIMIT_*`); `0` disables a limit.

## Trade-offs

- **Per process.** N API replicas give a client N times the limit. A shared
  limit needs Redis or PostgreSQL, a separate decision.
- **The IP is the TCP peer.** `X-Forwarded-For` is ignored, since trusting it
  lets clients choose their IP. Behind a proxy many clients share one failure
  bucket; since valid tokens are never blocked, their failures are only
  refused sooner. Trusted-proxy support comes with the proxy.
- The load test raises the per-user and money limits because it measures
  capacity, not the limiter.
- Passwords need their own, stricter limits ([ADR 0008](0008-login-abuse-protection.md)).
