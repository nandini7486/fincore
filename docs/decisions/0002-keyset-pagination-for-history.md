# 0002: Keyset (cursor) pagination for payment history

- **Status:** Accepted
- **Date:** 2026-11-24
- **Phase:** 2d (payment history)

## Context

`GET /api/v1/accounts/{account_id}/payments` returns an account's payments,
newest first, a page at a time (FR-07). `ORDER BY created_at DESC LIMIT 20
OFFSET 40` has two problems:

1. **Duplicates while data changes.** New payments between page requests shift
   every row down, so the client sees some payments twice.
2. **Slow deep pages.** `OFFSET n` reads and discards `n` rows.

## Decision

- Paginate on `(created_at, id)`: the next page is
  `WHERE (created_at, id) < (last_created_at, last_id)`. `id` breaks ties
  between payments created in the same microsecond.
- The cursor is opaque (base64url of `<RFC3339Nano>|<uuid>`) and strictly
  validated; anything else is `400 INVALID_CURSOR`.
- `limit` defaults to 20, accepts 1-100, otherwise `400 INVALID_LIMIT`. One
  extra row is fetched to decide whether `next_cursor` is set.
- History covers payments sent and received, so the query is a `UNION ALL` of
  two branches, each served by its own index:
  `(sender_account_id, created_at DESC, id DESC)` and the receiver equivalent.
  It reads `payments`, not `ledger_entries`, because failed payments have no
  ledger entries.
- `GET /api/v1/notifications` uses the same cursor (`internal/platform/cursor`),
  served by `notifications (user_id, created_at DESC, id DESC)`.

Measured on 200,000 payments: each branch is an index-only scan reading only
the rows it returns (no sort), about 0.25 ms per page at any depth.

## Trade-offs

- Clients can only move forward page by page; there is no "jump to page 37".
  That fits statements and feeds.
- The cursor format can change later without breaking clients, because it is
  opaque.
