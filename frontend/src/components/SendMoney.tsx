import { useRef, useState, type FormEvent } from "react";
import { api, ApiError, newIdempotencyKey, type Account, type Session } from "../lib/api";
import { formatINR, parseAmount } from "../lib/money";

const ACCOUNT_ID = /^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$/;

/**
 * Whether the server definitely decided this request, so a new attempt
 * needs a new Idempotency-Key. Network errors, 429 and 5xx are not decided:
 * the same key is sent again, and the payment happens at most once.
 */
export function decided(err: unknown): boolean {
  return err instanceof ApiError && err.status < 500 && err.status !== 429;
}

export function SendMoney({ session, accounts, onSent }: { session: Session; accounts: Account[]; onSent: () => void }) {
  const [from, setFrom] = useState("");
  const [to, setTo] = useState("");
  const [amount, setAmount] = useState("");
  const [result, setResult] = useState<{ ok: boolean; text: string } | null>(null);
  const [busy, setBusy] = useState(false);
  // One key per payment the user means to make, kept across retries.
  const key = useRef<string | null>(null);

  const sender = from || accounts[0]?.account_id || "";
  const parsed = parseAmount(amount.trim());
  const toValid = ACCOUNT_ID.test(to.trim());
  const problem =
    !sender ? "Open an account first." :
    !toValid && to ? "Enter the receiver's account ID." :
    to.trim().toLowerCase() === sender ? "Choose a different receiving account." :
    amount && !parsed ? "Amount: up to two decimals, more than ₹0.00 and at most ₹1,00,00,000.00." :
    null;

  function edited() {
    key.current = null; // a different payment: it gets a new key
    setResult(null);
  }

  async function submit(e: FormEvent) {
    e.preventDefault();
    if (problem || !parsed || !toValid) return;
    key.current ??= newIdempotencyKey();
    setBusy(true);
    try {
      const p = await api.pay(session, key.current, sender, to.trim(), parsed);
      key.current = null;
      setResult({ ok: true, text: `Sent ${formatINR(p.amount)}.` });
      setAmount("");
      onSent();
    } catch (err) {
      if (decided(err)) key.current = null;
      if (err instanceof ApiError && err.status === 422 && err.paymentId) onSent(); // a FAILED payment is in history
      setResult({
        ok: false,
        text: err instanceof ApiError
          ? err.message + (decided(err) ? "" : " Nothing was charged twice; you can retry safely.")
          : "Could not reach FinCore. You can retry safely: the payment will happen at most once.",
      });
    } finally {
      setBusy(false);
    }
  }

  return (
    <form className="card" onSubmit={submit} aria-label="Send money">
      <h2>Send money</h2>
      <label>
        From
        <select value={sender} onChange={(e) => { setFrom(e.target.value); edited(); }}>
          {accounts.map((a) => <option key={a.account_id} value={a.account_id}>{formatINR(a.balance)} · {a.account_id.slice(0, 8)}</option>)}
        </select>
      </label>
      <label>
        To account ID
        <input value={to} onChange={(e) => { setTo(e.target.value); edited(); }} placeholder="xxxxxxxx-xxxx-xxxx-xxxx-xxxxxxxxxxxx" spellCheck={false} />
      </label>
      <label>
        Amount (₹)
        <input value={amount} onChange={(e) => { setAmount(e.target.value); edited(); }} inputMode="decimal" placeholder="0.00" />
      </label>
      {problem && <p className="hint">{problem}</p>}
      {result && <p role={result.ok ? "status" : "alert"} className={result.ok ? "ok" : "error"}>{result.text}</p>}
      <button type="submit" disabled={busy || !!problem || !parsed || !toValid}>{busy ? "Sending…" : "Send"}</button>
    </form>
  );
}
