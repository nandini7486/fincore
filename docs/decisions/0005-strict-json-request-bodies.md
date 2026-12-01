# 0005: Strict JSON request bodies (no duplicate or case-variant keys)

- **Status:** Accepted
- **Date:** 2026-11-29
- **Phase:** 6 (adversarial hardening before V1)

## Context

An adversarial test sent a payment with `"amount":"1.00","amount":"900.00"`.
The API returned `201` and moved **₹900.00**. Go's `encoding/json` lets the
last duplicate win, matches keys case-insensitively (`"AMOUNT"` fills
`amount`), and with `Decoder.More()` ignores a stray `}` after the object.

The API was self-consistent, but a gateway, WAF, fraud rule or request log that
reads the *first* `amount` sees ₹1.00 while the ledger records ₹900.00: JSON
parameter pollution, a known attack on payment APIs.

## Decision

`decodeJSONBody` rejects with `400 INVALID_REQUEST`, before any money code
runs, a body that:

1. is not exactly one JSON object;
2. has a key that is not **exactly** a field's JSON name (case-sensitive);
3. has any key **more than once**;
4. has anything but whitespace after the closing `}`;
5. exceeds the endpoint's size cap.

It reads the capped body once, walks the top-level keys with
`json.Decoder.Token`, then decodes with `DisallowUnknownFields`. Query strings
follow the same rule: a repeated `limit` or `cursor` is a `400`.

## Trade-offs

- One body has one meaning, whoever parses it.
- Clients sending `"Amount"` or duplicate keys now get a `400`; the API has
  always documented exact lower-case names.
- The body (at most 4 KiB) is parsed twice; the load test's p99 guard still
  passes.
- When `encoding/json/v2` (strict by default) is stable, its options can
  replace this check.
