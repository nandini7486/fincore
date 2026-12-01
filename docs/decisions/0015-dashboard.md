# 0015: The dashboard: a plain React app behind nginx

- **Status:** Accepted
- **Date:** 2026-12-01
- **Phase:** 11b

## Context

Phase 11 needs a dashboard where a person signs in, sees balances, sends
money, reads history, and sees money arrive live (ADR 0014). It is a client of
the same public API, with no special access.

## Decision

1. **Plain React + TypeScript (strict) built with Vite.**
   - No UI framework, state library or router: the app is a handful of
     screens.
   - Dependencies are pinned exactly and installed from the lock file.
2. **Money stays decimal strings.**
   - Amounts are checked by the same rules as the API's `money.Parse` and
     formatted with Indian grouping, never converted to JavaScript numbers.
3. **Each payment carries one `Idempotency-Key` for as long as its outcome is
   unknown.**
   - Unknown means a network error, `429` or `5xx`: a retry reuses the key,
     so the payment happens at most once.
   - Any other answer is decided, and the next attempt is a new payment
     with a new key.
4. **Sessions.**
   - The access token is kept only in memory.
   - The refresh token is kept in `sessionStorage`, so this tab survives a
     reload and other tabs and later visits do not get it.
   - Refreshes are single-flight: refresh tokens are single use, and two
     concurrent refreshes would look like theft and end every session
     (ADR 0007).
   - **Sign-out** ends the tab at once and asks the server to end the
     session (best effort: if the server cannot be reached, the token is
     forgotten anyway). **Sign out everywhere** waits for the server, and on
     failure says so and keeps the tab signed in. It must not look done when
     it was not.
   - **Generations:** every sign-in and sign-out starts a new one, and
     answers to requests from an older one are dropped. A refresh that
     answers after sign-out cannot sign the tab back in, and a request from
     the previous user is never retried with the next user's token.
   - **Duplicated tabs:** "Duplicate tab" copies `sessionStorage`, refresh
     token included, and two tabs spending one token looks like theft. Each
     page has a random holder ID stored next to the token. On load, a tab
     asks over a `BroadcastChannel` whether the holder is still open (150 ms
     wait). If it is, this tab is a copy: it drops the token and asks the
     user to sign in.
   - **Resuming after a reload:** only a refused session shows the sign-in
     form, with the reason. A network failure offers "Try again" instead.
5. **The live stream is read with `fetch`, not `EventSource`.**
   - The token stays in a header, out of URLs and logs.
   - The client reconnects with backoff and `Last-Event-ID`, and refreshes
     when the server says `reauthenticate`.
   - It shows each notification once: the stream and the first list load
     overlap.
6. **nginx serves the app and proxies `/api`.**
   - Same origin, so no CORS.
   - The image runs as non-root (`nginx-unprivileged`) behind the opt-in
     `web` Compose profile.
   - A strict Content Security Policy is set (`default-src 'self'`, no
     inline script), along with `X-Frame-Options: DENY` and
     `Referrer-Policy: no-referrer`.
   - The stream location is unbuffered with a long read timeout, and hashed
     assets are cached for good.
7. **A trusted proxy, explicitly.**
   - Behind nginx every request would come from one address, merging all
     users' per-IP limits and hiding clients in the audit log.
   - nginx sets `X-Real-IP`, and the API believes it **only** from addresses
     in `TRUSTED_PROXIES`. In Compose that is nginx's fixed address on a
     fixed subnet.
   - `X-Forwarded-For` is never read. A forged `X-Real-IP` from anyone else
     is ignored.

## Trade-offs

- **`sessionStorage` is readable by script on the page.** An XSS bug could
  steal the refresh token. The CSP forbids inline and third-party script,
  which is the main defence.
  - An `HttpOnly` cookie would be stronger, but it needs CSRF protection on
    a bearer-token API. A later change can move the refresh token there.
- **The fixed Compose subnet (172.30.57.0/24) may clash with a local
  network.** Change it, together with `TRUSTED_PROXIES`.
- **No server-side rendering or routing.** Every path serves the one page.
  That is enough for a signed-in dashboard.

- **Duplicate-tab detection needs the original to answer.** A tab the
  browser has frozen in the background, or a browser without
  `BroadcastChannel`, does not answer within 150 ms. The copy then keeps
  the token. Whichever tab refreshes second, more than 30 s after the first
  (the ADR 0007 retry window), ends every session, as before this check.

## Tests

- **Unit:** money rules, the SSE parser at every possible chunk boundary,
  single-flight refresh, error envelopes, and the reconnect loop
  (`Last-Event-ID`, de-duplication, re-authentication).
- **Component** (Testing Library, fake API):
  - login, and sending money with key reuse across a `503`
  - a `422` shown with its reason
  - a live notification shown once, with the balance reloaded
  - sign-out forgets the token and stops the live stream
  - sign-in and sign-out races (`signout.test.ts`): a refresh or sign-in
    answering after sign-out, a previous user's request answered with `401`
    after the next user signs in, an unreachable server, sign out
    everywhere failing, signing out twice, and duplicated tabs
- **End to end** (`web-check.sh`, real containers, Playwright with two
  browsers):
  - a payment appears live in the receiver's open dashboard
  - a refused payment shows its reason
  - a reload keeps the session; "sign out everywhere" ends it, including an
    open dashboard on another device, without a reload
  - a lost refresh answer followed by a reload, a duplicated tab, tokens
    dead the moment the tab signs out, and an unreachable server on reload
  - afterwards, no `auth.refresh_reuse` in the audit log: no browser
    session was mistaken for a stolen one
  - CSP, SPA routing, unbuffered streaming through nginx, and the real
    client address through the proxy
  - Negative controls: trusting no proxy, and trusting everyone, each fail
    the client-address checks.
