// Money is handled as decimal strings ("2000.00"), exactly as the API sends
// it, and never as JavaScript numbers: 0.1 + 0.2 !== 0.3. These functions
// only check and reformat strings; amounts are never converted to floats.

/** The largest single payment the API accepts: ₹1,00,00,000.00. */
export const MAX_AMOUNT = "10000000.00";

const AMOUNT = /^(0|[1-9][0-9]{0,7})(\.[0-9]{1,2})?$/;

/**
 * Checks an amount the way the API does (money.Parse): ASCII digits, at most
 * two decimals, no sign, exponent, spaces, commas or leading zeros, greater
 * than zero and at most MAX_AMOUNT. Returns the normalised "1234.50" form,
 * or null if the API would refuse it.
 */
export function parseAmount(input: string): string | null {
  const m = AMOUNT.exec(input);
  if (!m) return null;
  const whole = m[1] ?? "";
  const frac = (m[2] ?? ".").slice(1).padEnd(2, "0");
  const normalised = `${whole}.${frac}`;
  if (/^0\.00$/.test(normalised)) return null;
  if (compareAmounts(normalised, MAX_AMOUNT) > 0) return null;
  return normalised;
}

/** Compares two normalised non-negative amounts ("12.30"): -1, 0 or 1. */
export function compareAmounts(a: string, b: string): number {
  const pad = (s: string) => s.padStart(20, "0");
  return pad(a) < pad(b) ? -1 : pad(a) > pad(b) ? 1 : 0;
}

/**
 * Formats an API amount ("1234567.80", possibly negative) for people, with
 * the rupee sign and Indian digit grouping: "₹12,34,567.80".
 */
export function formatINR(amount: string): string {
  const neg = amount.startsWith("-");
  const [whole = "0", frac = "00"] = (neg ? amount.slice(1) : amount).split(".");
  let grouped = whole;
  if (whole.length > 3) {
    const last3 = whole.slice(-3);
    let rest = whole.slice(0, -3);
    const pairs: string[] = [];
    while (rest.length > 2) {
      pairs.unshift(rest.slice(-2));
      rest = rest.slice(0, -2);
    }
    grouped = [rest, ...pairs, last3].join(",");
  }
  return `${neg ? "-" : ""}₹${grouped}.${frac.padEnd(2, "0")}`;
}
