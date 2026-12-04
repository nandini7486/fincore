# 0017: Email receipts and security emails

- **Status:** Accepted
- **Date:** 2026-12-04
- **Phase:** 13a (email)

## Context

Payment apps email a receipt for every payment, and they email the user
right away when something security-sensitive happens on the account. FinCore
already tells users in the app (ADR 0014) and merchants by webhook (ADR
0016). Email is the last of these channels.

No real email may leave a developer's machine, and the project uses no
paid provider. Locally, and in the free deployment, mail goes to
[Mailpit](https://mailpit.axllent.org/), an SMTP server that keeps every
message and shows it in a web page.

User names and email addresses are only loosely checked: a name may hold
any characters, and an address only needs an `@`. Both end up in an email,
and a line break in a header lets whoever chose it add headers of their own
(`Bcc:`, a second body). Most of the design follows from that.

## Decision

### What is sent

| Email | To | When | Can be turned off |
|---|---|---|---|
| Payment sent | the sender | a transfer succeeds | yes |
| Payment received | the receiver | a transfer succeeds | yes |
| Money added | the receiver | a top-up succeeds | yes |
| Signed out everywhere | the user | a refresh token was reused (theft, ADR 0007) and every session was ended | **no** |
| Password changed | the user | the password was changed (which also ends every other session) | **no** |
| Webhook added | the user | a webhook endpoint is registered | **no** |
| Webhook secret changed | the user | a webhook secret is rotated | **no** |

A webhook decides where the user's payment data goes, so adding one or
changing its secret is a security event, like a new payee.

Receipts carry the amount, the other party's name, the payment ID and the
time (IST). **No balances**: email is less private than the app, and the
same rule holds for webhooks. Every email says how to turn receipts off,
and that security emails cannot be turned off.

`PUT /api/v1/me/preferences` with `{"email_receipts": false}` turns
receipts off; `GET` reads it. Off means receipts for events from then on
are not queued.

### How it is sent

1. **Everything goes through the outbox** (ADR 0004). Payments already
   write `payment.succeeded` and `topup.succeeded`. The API now also writes
   `security.sessions_ended`, `security.password_changed`,
   `webhook.created` and `webhook.secret_rotated`, in the transaction that
   makes the change; none of them carries a secret. The API needs no SMTP
   settings, and a crash cannot lose an email or send one
   for a change that rolled back.
2. **Queueing is a handler.** It inserts one `email_messages` row per
   email, with the address, subject and body fixed at that moment.
   `UNIQUE (event_id, kind)` makes a redelivered event harmless.
3. **Sending happens outside any transaction**, as for webhooks: a sender
   claims a due message with `FOR UPDATE SKIP LOCKED` and a 60 s lease,
   commits, talks SMTP, then records the result. Delivery is at least
   once; each message has a stable `Message-ID` so a mail client shows a
   duplicate once.
4. **Retries:** a temporary failure (network, a `4xx` reply) is retried
   with backoff doubling from 30 s, capped at 1 hour, for 24 hours. A
   permanent `5xx` reply (for example, no such mailbox) fails the message at
   once: retrying would not help.
5. **Email off:** with `SMTP_ADDR` empty the worker sends no email and the
   new event types are acknowledged without queueing anything, so they do
   not pile up as failed outbox events.

### Header injection

- **No user text in a header.** The subject is fixed text and the amount
  (`Payment received: ₹250.00`); names appear only in the body.
- **The recipient address must be a plain address**, checked with
  `net/mail` when queued: no display name or comment, at most 254 bytes,
  and printable ASCII only. `net/mail` alone accepts some Unicode line
  breaks (NEL, U+2028) in an address, and this sender does not offer
  SMTPUTF8, so internationalised addresses are refused too. A message to anything else is stored as
  `failed` (`invalid recipient address`) and never sent.
- Headers are built by one function; the subject is RFC 2047-encoded (it
  holds `₹`), and the body is quoted-printable UTF-8. `net/smtp` also
  refuses a line break in `MAIL FROM` and `RCPT TO`.
- **Names in the body** lose control characters and Unicode direction
  overrides (`U+202E` can make "Alice" read as something else), and are cut
  to 80 characters.

### Transport

- The local Mailpit answers only `localhost` and `127.0.0.1` as `Host`
  headers, so a web page cannot read the inbox through DNS rebinding, and
  its update check is off.
- `SMTP_TLS=starttls` (the default) requires STARTTLS and fails rather than
  fall back to plain text. `none` is for Mailpit on Docker's network only.
- Optional `SMTP_USERNAME`/`SMTP_PASSWORD` use `PLAIN` auth, which Go
  refuses over an unencrypted connection to anything but localhost.
- A 30-second deadline covers the whole conversation.

### Storage and roles

`email_messages` holds addresses and payment details, so the AI service's
role cannot read it. `fincore_app` may update only the columns sending
changes, and cannot delete rows. `users.email_receipts` is the only column
of `users` it may now update for this.

### Monitoring

- `fincore_email_messages_total{result}`, and gauges of pending and
  overdue messages.
- `FinCoreEmailsStuck` (warning): a message due more than 2 minutes ago and
  not yet attempted, for 10 minutes, means the senders are not running.
  Email is less urgent than webhooks, which merchants depend on.
- `FinCoreEmailErrorsHigh` (warning): more than half of attempts failing
  for 30 minutes, with some traffic. Unlike webhooks, where a failing
  receiver is the merchant's, every email goes through our own relay, so a
  high failure rate is always ours to fix.
- A Grafana "Email" row.

## Trade-offs

- Mailpit receives everything; nothing reaches a real inbox. Sending for
  real needs a provider and a verified domain (SPF, DKIM, DMARC), which are
  outside a free, self-hosted project. The sender works with any SMTP relay
  that offers STARTTLS.
- There is no email verification, so the address may not be the user's.
  Users are created by an administrator (`fincorectl`), who is trusted to
  enter it.
- Messages are kept indefinitely, like the audit log. A retention job
  belongs with a data-retention policy.
- The time zone is IST for everyone, since FinCore is INR-only.
