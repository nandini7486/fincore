import { useState } from "react";
import { api, type Account, type Session } from "../lib/api";
import { formatINR } from "../lib/money";

interface Props {
  session: Session;
  accounts: Account[];
  selected: string | null;
  onSelect: (id: string) => void;
  onOpened: () => void;
}

export function Accounts({ session, accounts, selected, onSelect, onOpened }: Props) {
  const [error, setError] = useState<string | null>(null);
  return (
    <div className="card">
      <h2>Your accounts</h2>
      {accounts.length === 0 && <p>No accounts yet.</p>}
      <ul className="accounts">
        {accounts.map((a) => (
          <li key={a.account_id}>
            <button className={a.account_id === selected ? "account selected" : "account"} onClick={() => onSelect(a.account_id)}>
              <span className="balance" data-testid={`balance-${a.account_id}`}>{formatINR(a.balance)}</span>
              <code>{a.account_id}</code>
              {a.status !== "ACTIVE" && <span className="badge">{a.status}</span>}
            </button>
          </li>
        ))}
      </ul>
      <button onClick={() => api.openAccount(session).then(onOpened, () => setError("Could not open an account."))}>Open an account</button>
      {error && <p role="alert" className="error">{error}</p>}
    </div>
  );
}
