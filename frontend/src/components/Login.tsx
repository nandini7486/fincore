import { useState, type FormEvent } from "react";
import { api, ApiError, type Me, type Session } from "../lib/api";

export function Login({ session, notice, onSignedIn }: { session: Session; notice?: string | null; onSignedIn: (me: Me) => void }) {
  const [email, setEmail] = useState("");
  const [password, setPassword] = useState("");
  const [error, setError] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);

  async function submit(e: FormEvent) {
    e.preventDefault();
    setBusy(true);
    setError(null);
    try {
      await session.login(email, password);
      onSignedIn(await api.me(session));
    } catch (err) {
      setError(err instanceof ApiError ? err.message : "Could not reach FinCore. Check your connection.");
    } finally {
      setBusy(false);
    }
  }

  return (
    <main className="centre">
      <form className="card login" onSubmit={submit}>
        <h1>FinCore</h1>
        {notice && !error && <p role="status" className="notice">{notice}</p>}
        <label>
          Email
          <input type="email" autoComplete="username" required value={email} onChange={(e) => setEmail(e.target.value)} />
        </label>
        <label>
          Password
          <input type="password" autoComplete="current-password" required value={password} onChange={(e) => setPassword(e.target.value)} />
        </label>
        {error && <p role="alert" className="error">{error}</p>}
        <button type="submit" disabled={busy}>{busy ? "Signing in…" : "Sign in"}</button>
      </form>
    </main>
  );
}
