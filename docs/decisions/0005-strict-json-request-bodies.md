# 0005: Strict JSON request bodies (no duplicate or case-variant keys)

- **Status:** Accepted
- **Date:** 2026-11-29
- **Phase:** 6 (adversarial hardening before V1)

## Context

An adversarial test sent this payment body:

```json
{"sender_account_id":"…","receiver_account_id":"…","amount":"1.00","amount":"900.00","currency":"INR"}
```

The API returned `201` and moved **₹900.00**. Go's `encoding/json`:

- lets the **last** duplicate key win,
- matches keys **case-insensitively** (`"AMOUNT"`, `"Amount"` fill `amount`),
- with `Decoder.More()`, does not notice a stray `}` or `]` after the object.

On its own the API was consistent: it charged the amount it parsed, and the
idempotency fingerprint uses the parsed fields. The danger is **disagreement
between components**. A gateway, WAF, fraud rule or request log that reads the
*first* `amount` sees ₹1.00 while the ledger records ₹900.00. This is the JSON
form of HTTP parameter pollution and request smuggling, and payment APIs are
a target for it.

## Decision

`decodeJSONBody` rejects with `400 INVALID_REQUEST`, before any money code runs,
a body that:

1. is not exactly one JSON object (arrays, strings, `null`, second objects);
2. has any key that is not **exactly** a field's JSON name (case-sensitive);
3. has any key **more than once**;
4. has anything but whitespace after the closing `}`;
5. exceeds the endpoint's size cap.

It reads the capped body once, walks the top-level object's keys with
`json.Decoder.Token`, then decodes with `DisallowUnknownFields`. The same
reasoning applies to query strings: a repeated `limit` or `cursor` is
rejected instead of silently using the first value.

## Consequences

- One body has one meaning, whoever parses it.
- Clients that send `"Amount"` or duplicate keys now get a `400`. No
  documented client does; the API has always documented exact lower-case names.
- The body is parsed twice (keys, then values). It is at most 4 KiB, and the
  steady load test's p99 guard still passes (see the PR).
- When `encoding/json/v2` (which rejects duplicates and is case-sensitive by
  default) is stable, this check can be replaced by its options.

## Tests

`internal/httpapi/adversarial_test.go`: `TestJSONSmugglingIsRejected` (9
cases), `TestMalformedBodies` (18), `TestRepeatedValidCursorIsRejected`.
Each fix was mutation-checked: removing the duplicate, exact-name or
trailing-data rule makes the tests fail.
