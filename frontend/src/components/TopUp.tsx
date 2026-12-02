import { useRef, useState, type FormEvent } from "react";
import { api, ApiError, newIdempotencyKey, type Session } from "../lib/api";
import { formatINR, parseAmount } from "../lib/money";
import { decided } from "./SendMoney";

/** Admins fund an account from the treasury. */
export function TopUp({ session, onDone }: { session: Session; onDone: () => void }) {
  const [account, setAccount] = useState("");
  const [amount, setAmount] = useState("");
  const [result, setResult] = useState<{ ok: boolean; text: string } | null>(null);
  const key = useRef<string | null>(null);
  const parsed = parseAmount(amount.trim());

  async function submit(e: FormEvent) {
    e.preventDefault();
    if (!parsed || !account.trim()) return;
    key.current ??= newIdempotencyKey();
    try {
      const p = await api.topUp(session, key.current, account.trim(), parsed);
      key.current = null;
      setResult({ ok: true, text: `Added ${formatINR(p.amount)}.` });
      onDone();
    } catch (err) {
      if (decided(err)) key.current = null;
      setResult({ ok: false, text: err instanceof ApiError ? err.message : "Could not reach FinCore; retry safely." });
    }
  }

  const edit = (f: (v: string) => void) => (v: string) => { f(v); key.current = null; setResult(null); };
  return (
    <form className="card" onSubmit={submit} aria-label="Top up">
      <h2>Top up (admin)</h2>
      <label>Account ID<input value={account} onChange={(e) => edit(setAccount)(e.target.value)} spellCheck={false} /></label>
      <label>Amount (₹)<input value={amount} onChange={(e) => edit(setAmount)(e.target.value)} inputMode="decimal" /></label>
      {result && <p role={result.ok ? "status" : "alert"} className={result.ok ? "ok" : "error"}>{result.text}</p>}
      <button type="submit" disabled={!parsed || !account.trim()}>Top up</button>
    </form>
  );
}
