# 0006: Rate limiting

- **Status:** Accepted
- **Date:** 2026-11-29
- **Phase:** 7a

## Context

V1 shipped with a documented weakness: every request with a missing or
invalid token wrote one `auth.failure` row to the append-only audit log,
which can never be deleted. Anyone could grow it without limit by sending
junk. Nothing limited how fast one user could call the API, or move money.

## Decision

Three token-bucket limiters (`internal/ratelimit`), each in memory and bounded:

| Limit | Key | Default | Applies to | Over the limit |
|---|---|---|---|---|
| Auth failures | client IP | 10/min, burst 20 | missing or invalid tokens | `429`, **not audited** |
| Per user | user ID | 50/s, burst 100 | every authenticated request | `429` |
| Money writes | user ID | 10/s, burst 20 | `POST /payments`, `POST /accounts/{id}/topups` | `429` |

Details that matter:

1. **Failures are limited, not IPs.** A request with a *valid* token is never
   refused because its IP has sent bad ones. Users behind the same NAT or
   proxy are not locked out by one client. (Guessing a 256-bit token is
   hopeless anyway; the goal is to bound the cost of junk, not stop guessing.)
2. **Refusals are not audited**, which is the point of the first limit. They
   are counted in `fincore_rate_limited_total{limit}` instead.
3. **Limits run before the handler**, so a refused payment never claims its
   `Idempotency-Key`. Retrying later with the same key charges exactly once.
4. **Memory is bounded:** at most `RATE_LIMIT_MAX_KEYS` (100,000) buckets per
   limiter. The least recently *used* bucket is evicted, so cycling through
   IPs cannot reset a busy client's bucket.
5. Every value is configurable (`RATE_LIMIT_*`); `0` disables a limit.

## Consequences and limitations

- **Per process.** With N API replicas, a client gets N times the limit.
  Acceptable for a single-node deployment. A shared limit would need Redis or
  PostgreSQL, which is a separate decision.
- **The IP is the TCP peer.** `X-Forwarded-For` is ignored on purpose, since
  trusting it lets clients choose their IP. Behind a reverse proxy, or via
  Docker's published ports, many clients can share one peer address and so
  share one *failure* bucket. Because valid tokens are never blocked, the
  only effect is that their failures are refused sooner. Trusted-proxy
  support comes with the proxy.
- The load test raises the per-user and money limits, because it measures
  capacity rather than the limiter. Its reports say so.
- Login (Phase 7b) will need its own, stricter limits: passwords are guessable
  and tokens are not.

## Tests

- `internal/ratelimit` (fake clock, no sleeps): exact burst and refill,
  independent keys, memory bounded after 1,000,000 distinct keys, LRU eviction
  never resets a busy key, exactly `burst` allowed out of 1,000 concurrent
  calls (`-race`), disabled limiters.
- `httpapi/ratelimit_test.go`: 53 bad tokens → 3 audit rows; a valid token from
  the limited IP still works; other IPs unaffected; refill; per-user (not
  per-IP) keying; a refused payment writes nothing and keeps its key; top-ups
  share the money limit; no route becomes reachable without a token.
- `compose-check.sh`: in the deployed container, 40 bad tokens → 20 audit rows
  and `429`s, a valid token still works, and the metric is counted.
- 8 mutations, all caught.
