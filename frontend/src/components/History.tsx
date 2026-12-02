import { useEffect, useState } from "react";
import { api, type Payment, type Session } from "../lib/api";
import { formatINR } from "../lib/money";

const REASONS: Record<string, string> = {
  INSUFFICIENT_FUNDS: "insufficient funds",
  ACCOUNT_INACTIVE: "account not active",
  CURRENCY_MISMATCH: "currency mismatch",
};

export function History({ session, accountId, version }: { session: Session; accountId: string; version: number }) {
  const [items, setItems] = useState<Payment[]>([]);
  const [next, setNext] = useState<string | null>(null);
  const [error, setError] = useState<string | null>(null);

  useEffect(() => {
    let current = true;
    api.history(session, accountId).then((page) => {
      if (!current) return;
      setItems(page.payments);
      setNext(page.next_cursor);
      setError(null);
    }, () => current && setError("Could not load the history."));
    return () => { current = false; };
  }, [session, accountId, version]);

  async function more() {
    if (!next) return;
    try {
      const page = await api.history(session, accountId, next);
      setItems((cur) => [...cur, ...page.payments]);
      setNext(page.next_cursor);
    } catch {
      setError("Could not load more.");
    }
  }

  return (
    <div className="card">
      <h2>History</h2>
      {items.length === 0 && !error && <p>No payments yet.</p>}
      <table className="history">
        <tbody>
          {items.map((p) => {
            const out = p.sender_account_id === accountId;
            return (
              <tr key={p.payment_id} className={p.status === "FAILED" ? "failed" : ""}>
                <td>{new Date(p.created_at).toLocaleString("en-IN")}</td>
                <td>{p.type === "TOPUP" ? "Top-up" : out ? "Sent" : "Received"}</td>
                <td className="amount">{out ? "−" : "+"}{formatINR(p.amount)}</td>
                <td>{p.status === "FAILED" ? `Failed: ${REASONS[p.failure_reason ?? ""] ?? p.failure_reason}` : "Done"}</td>
              </tr>
            );
          })}
        </tbody>
      </table>
      {error && <p role="alert" className="error">{error}</p>}
      {next && <button onClick={() => void more()}>Load more</button>}
    </div>
  );
}
