# 0001: Return 404 for every account the caller may not see

- **Status:** Accepted
- **Date:** 2026-11-24
- **Phase:** 2b (accounts)

## Context

`GET /api/v1/accounts/{account_id}` is owner-only (FR-09). A caller can ask for
an ID that is malformed, does not exist, belongs to another user, or is the
system treasury. If these get different answers (`400`, `404`, `403`), the API
becomes an oracle for which accounts exist and whose they are: the first step
of **broken object level authorization (BOLA / IDOR)**, the top OWASP API risk.

## Decision

- All four cases return the same `404 ACCOUNT_NOT_FOUND` with the same message
  (NFR-05).
- Malformed IDs are rejected before querying.
- An account that **exists but belongs to someone else** (including the
  treasury) writes a best-effort `authz.denied` audit record. Missing and
  malformed IDs are not audited: they reveal nothing and only add noise.
- Ownership is checked against the identity from the bearer token, never a
  request field.

## Trade-offs

- Clients cannot tell "not yours" from "does not exist"; reviewers still see
  probing in the audit log.
- The "exists but not yours" path does an extra audit insert, so its timing
  differs slightly. Acceptable for V1; the write can move off the request path
  (e.g. via the outbox) if needed.
