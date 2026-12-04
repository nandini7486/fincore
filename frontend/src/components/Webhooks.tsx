import { useEffect, useState, type FormEvent } from "react";
import { api, ApiError, type Session, type Webhook, type WebhookDelivery } from "../lib/api";

const failure = (e: unknown, fallback: string) => (e instanceof ApiError ? e.message : fallback);

/**
 * A merchant's webhooks (ADR 0016): add, remove and rotate endpoints, read
 * each one's deliveries and resend a failed one. A signing secret is shown
 * once, right after it is made.
 */
export function Webhooks({ session }: { session: Session }) {
  const [hooks, setHooks] = useState<Webhook[]>([]);
  const [url, setUrl] = useState("");
  const [secret, setSecret] = useState<{ url: string; secret: string; rotated: boolean } | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [open, setOpen] = useState<string | null>(null);
  const [confirming, setConfirming] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);
  const [version, setVersion] = useState(0);

  useEffect(() => {
    let current = true;
    api.webhooks(session).then((list) => current && setHooks(list), () => current && setError("Could not load your webhooks."));
    return () => { current = false; };
  }, [session, version]);

  async function act(fn: () => Promise<void>, fallback: string) {
    setBusy(true);
    setError(null);
    try {
      await fn();
    } catch (e) {
      setError(failure(e, fallback));
    } finally {
      setBusy(false);
    }
  }

  const add = (e: FormEvent) => {
    e.preventDefault();
    void act(async () => {
      const w = await api.addWebhook(session, url.trim());
      setSecret({ url: w.url, secret: w.secret ?? "", rotated: false });
      setUrl("");
      setVersion((v) => v + 1);
    }, "Could not add the webhook.");
  };
  const rotate = (w: Webhook) => void act(async () => {
    const r = await api.rotateWebhookSecret(session, w.webhook_id);
    setSecret({ url: r.url, secret: r.secret ?? "", rotated: true });
  }, "Could not rotate the secret.");
  const remove = (w: Webhook) => void act(async () => {
    await api.removeWebhook(session, w.webhook_id);
    setConfirming(null);
    if (open === w.webhook_id) setOpen(null);
    setVersion((v) => v + 1);
  }, "Could not remove the webhook.");

  return (
    <div className="card" aria-label="Webhooks">
      <h2>Webhooks</h2>
      <p className="muted">FinCore signs a message to each URL when money moves in or out of your accounts.</p>
      {secret && (
        <div role="status" className="secret">
          <p>
            {secret.rotated ? "New signing secret" : "Signing secret"} for <code>{secret.url}</code>. Copy it now: it
            will not be shown again.{secret.rotated && " The previous secret keeps signing for 24 hours."}
          </p>
          <code data-testid="webhook-secret">{secret.secret}</code>
          <div className="row">
            <button type="button" onClick={() => void navigator.clipboard?.writeText(secret.secret).catch(() => {})}>Copy</button>
            <button type="button" className="link" onClick={() => setSecret(null)}>I have saved it</button>
          </div>
        </div>
      )}
      {error && <p role="alert" className="error">{error}</p>}
      <ul className="hooks">
        {hooks.map((w) => (
          <li key={w.webhook_id}>
            <code>{w.url}</code>
            <div className="row">
              <button type="button" className="link" onClick={() => setOpen(open === w.webhook_id ? null : w.webhook_id)}>
                {open === w.webhook_id ? "Hide deliveries" : "Deliveries"}
              </button>
              <button type="button" className="link" disabled={busy} onClick={() => rotate(w)}>Rotate secret</button>
              {confirming === w.webhook_id
                ? <button type="button" className="link danger" disabled={busy} onClick={() => remove(w)}>Confirm remove</button>
                : <button type="button" className="link" onClick={() => setConfirming(w.webhook_id)}>Remove</button>}
            </div>
            {open === w.webhook_id && <Deliveries session={session} webhook={w} />}
          </li>
        ))}
        {hooks.length === 0 && <li className="muted">No webhooks yet.</li>}
      </ul>
      <form onSubmit={add} aria-label="Add webhook">
        <label>URL<input value={url} onChange={(e) => setUrl(e.target.value)} placeholder="https://example.com/fincore" spellCheck={false} /></label>
        <button type="submit" disabled={busy || !url.trim()}>Add webhook</button>
      </form>
    </div>
  );
}

const STATUS: Record<WebhookDelivery["status"], string> = { delivered: "Delivered", pending: "Retrying", failed: "Failed" };

function Deliveries({ session, webhook }: { session: Session; webhook: Webhook }) {
  const [items, setItems] = useState<WebhookDelivery[]>([]);
  const [next, setNext] = useState<string | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [version, setVersion] = useState(0);

  useEffect(() => {
    let current = true;
    api.webhookDeliveries(session, webhook.webhook_id).then((page) => {
      if (!current) return;
      setItems(page.deliveries);
      setNext(page.next_cursor);
    }, () => current && setError("Could not load deliveries."));
    return () => { current = false; };
  }, [session, webhook.webhook_id, version]);

  async function more() {
    if (!next) return;
    try {
      const page = await api.webhookDeliveries(session, webhook.webhook_id, next);
      setItems((cur) => [...cur, ...page.deliveries]);
      setNext(page.next_cursor);
    } catch (e) {
      setError(failure(e, "Could not load more."));
    }
  }

  async function resend(d: WebhookDelivery) {
    setError(null);
    try {
      await api.resendDelivery(session, webhook.webhook_id, d.delivery_id);
      setVersion((v) => v + 1);
    } catch (e) {
      setError(failure(e, "Could not resend."));
    }
  }

  return (
    <div className="deliveries">
      {error && <p role="alert" className="error">{error}</p>}
      {items.length === 0 && !error && <p className="muted">Nothing sent yet.</p>}
      {items.length > 0 && (
        <table>
          <thead><tr><th>When</th><th>Event</th><th>Status</th><th>Attempts</th><th>Last answer</th><th /></tr></thead>
          <tbody>
            {items.map((d) => (
              <tr key={d.delivery_id} data-testid={`delivery-${d.delivery_id}`}>
                <td>{new Date(d.created_at).toLocaleString()}</td>
                <td>{d.event_type} ({d.direction})</td>
                <td className={d.status}>{STATUS[d.status]}</td>
                <td>{d.attempts}</td>
                <td>{d.last_status_code ? `HTTP ${d.last_status_code}` : d.last_error ?? "—"}</td>
                <td>{d.status === "failed" && <button type="button" className="link" onClick={() => void resend(d)}>Resend</button>}</td>
              </tr>
            ))}
          </tbody>
        </table>
      )}
      {next && <button type="button" className="link" onClick={() => void more()}>Load more</button>}
    </div>
  );
}
