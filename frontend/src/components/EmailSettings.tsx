import { useEffect, useState } from "react";
import { api, ApiError, type Session } from "../lib/api";

/**
 * Email receipts on or off (ADR 0017). Security emails (a password change,
 * every session ended, a webhook added or its secret changed) are always
 * sent, so they have no switch.
 */
export function EmailSettings({ session }: { session: Session }) {
  const [on, setOn] = useState<boolean | null>(null);
  const [saving, setSaving] = useState(false);
  const [error, setError] = useState<string | null>(null);

  useEffect(() => {
    let current = true;
    api.preferences(session).then(
      (p) => current && setOn(p.email_receipts),
      () => current && setError("Could not load your email settings."),
    );
    return () => { current = false; };
  }, [session]);

  async function change(next: boolean) {
    const before = on;
    setOn(next); // show the choice at once; put it back if the server refuses
    setSaving(true);
    setError(null);
    try {
      const p = await api.setEmailReceipts(session, next);
      setOn(p.email_receipts);
    } catch (e) {
      setOn(before);
      setError(e instanceof ApiError ? e.message : "Could not save your email settings.");
    } finally {
      setSaving(false);
    }
  }

  return (
    <div className="card" aria-label="Email settings">
      <h2>Email</h2>
      <label className="toggle">
        <input
          type="checkbox"
          checked={on ?? false}
          disabled={on === null || saving}
          onChange={(e) => void change(e.target.checked)}
        />
        Email me a receipt for every payment
      </label>
      <p className="muted">Security emails are always sent: a password change, being signed out everywhere, a webhook added or its secret changed.</p>
      {error && <p role="alert" className="error">{error}</p>}
    </div>
  );
}
