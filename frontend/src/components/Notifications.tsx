import type { Notification } from "../lib/api";

export function Notifications({ notes }: { notes: Notification[] }) {
  return (
    <div className="card">
      <h2>Notifications</h2>
      {notes.length === 0 && <p>Nothing yet.</p>}
      <ul className="notes" aria-label="Notifications">
        {notes.map((n) => (
          <li key={n.notification_id}>
            <span>{n.message}</span>
            <time dateTime={n.created_at}>{new Date(n.created_at).toLocaleString("en-IN")}</time>
          </li>
        ))}
      </ul>
    </div>
  );
}
