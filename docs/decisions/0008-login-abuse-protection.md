# 0008: Login abuse protection and self-service password change

- **Status:** Accepted
- **Date:** 2026-11-29
- **Phase:** 7c

## Context

The per-IP failure limit ([ADR 0006](0006-rate-limiting.md)) stops one address
from guessing, but not **password spraying**: many addresses each trying a few
passwords against one account. Users also had no way to change their own
password.

## Decision

### Per-account throttling

A limiter keyed by the **normalized email** (`lower(trim(email))`): burst 10,
then 1 attempt per minute, from **any** IP (`RATE_LIMIT_LOGIN_PER_ACCOUNT_*`).

1. **Reserve, then refund.** An attempt takes a token *before* the password
   check and returns it if the password is right, so exactly `burst` parallel
   guesses get through however many arrive at once.
2. **While throttled, even the correct password is refused.** Otherwise
   guessing could continue and a hit would still show.
3. **Unknown emails are throttled exactly like real ones**, so throttling does
   not reveal which accounts exist.
4. **Wrong current passwords on `POST /me/password` use the same bucket**, so a
   stolen access token cannot brute-force the password.

### Self-service password change

`POST /api/v1/me/password {current_password, new_password}`, authenticated.

- It **ends every other session** and returns a **fresh session** for this
  device.
- The current password is verified outside the transaction (it is slow);
  inside, the user row is locked and must still hold the verified hash,
  otherwise `409`. Two concurrent changes cannot both win.
- An account without a password gets `409 PASSWORD_NOT_SET`; an operator sets
  the first one.

### Password policy (NIST SP 800-63B)

- **Unicode NFKC normalization** when setting and verifying; length is checked
  after normalization. 12 to 256 bytes, **no composition rules**.
- **Rejected:** common passwords that pass the length rule, one repeated unit
  (`abcabcabcabc`), simple sequences, and passwords containing the user's
  email, its local part or their name. `WEAK_PASSWORD` says which rule failed.

### Audit strings are always storable

`audit_log.details` is `jsonb`, which rejects NUL. A request with `%00` in its
path made the best-effort audit insert fail, so it left **no audit row**
(present since Phase 2). `audit.Write` now replaces NUL and invalid UTF-8 with
`U+FFFD` for every caller. A NUL in the login email is treated as a wrong
credential, at the same cost.

## Trade-offs

- Anyone who knows an email can keep that account's *password* login
  throttled, at one wrong guess a minute. API tokens and existing sessions are
  unaffected. CAPTCHA, email unlock links or a second factor would remove this,
  but each needs infrastructure FinCore does not have. A slow, bounded nuisance
  is preferred to unlimited guessing.
- Composition rules are deliberately absent, following NIST.

<!-- Amendments are appended below this line, newest last. -->

## Amendment (2026-12-01): per-IP attempt limit before hashing

**Problem.** argon2id is deliberately slow and memory-hard, and only a few
hashes run at once. Every limit above was checked *after* hashing, so one
client spraying random emails kept the hashing slots busy. Every other
user's login then queued behind it.

**Decision.**
- A per-client limit on password attempts (login and password change)
  is checked **before** hashing, whatever the outcome.
- A client is an IPv4 address, or an IPv6 /64.
- The default is a burst of 30, then 30 per minute (`RATE_LIMIT_LOGIN_PER_IP_*`).
- A refusal costs no hash and writes no audit row.

**Trade-off.** This is the one limit that can refuse a correct password, from
an address sending more than 30 password attempts a minute. A person never
does that; a large office behind one NAT might, which is why the limit is
configurable. The per-account limit and its rules above are unchanged.
