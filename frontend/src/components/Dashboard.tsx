import { useCallback, useEffect, useState } from "react";
import { api, ApiError, type Account, type Me, type Notification, type Session } from "../lib/api";
import { followNotifications, type StreamState } from "../lib/stream";
import { Accounts } from "./Accounts";
import { History } from "./History";
import { Notifications } from "./Notifications";
import { SendMoney } from "./SendMoney";
import { TopUp } from "./TopUp";
import { Webhooks } from "./Webhooks";
import { EmailSettings } from "./EmailSettings";

export function Dashboard({ session, me }: { session: Session; me: Me }) {
  const [accounts, setAccounts] = useState<Account[]>([]);
  const [selected, setSelected] = useState<string | null>(null);
  const [notes, setNotes] = useState<Notification[]>([]);
  const [stream, setStream] = useState<StreamState>("connecting");
  const [version, setVersion] = useState(0); // bumps when money moved: reload balances and history

  const [signOutError, setSignOutError] = useState<string | null>(null);
  const [signingOut, setSigningOut] = useState(false);

  const reload = useCallback(() => setVersion((v) => v + 1), []);

  // Signing out of every device must not look done when it was not: on
  // failure the tab stays signed in and says so.
  async function signOutEverywhere() {
    setSigningOut(true);
    setSignOutError(null);
    try {
      await session.logout(true);
    } catch (e) {
      setSignOutError((e instanceof ApiError ? e.message : "Could not reach FinCore.") + " Other devices are still signed in; try again.");
      setSigningOut(false);
    }
  }

  useEffect(() => {
    let current = true;
    api.accounts(session).then((list) => {
      if (!current) return;
      setAccounts(list);
      setSelected((s) => s ?? list[0]?.account_id ?? null);
    }).catch(() => {});
    return () => { current = false; };
  }, [session, version]);

  useEffect(() => {
    const ctl = new AbortController();
    api.notifications(session).then((list) => setNotes((cur) => merge(cur, list))).catch(() => {});
    void followNotifications(session, {
      onNotification: (n) => {
        setNotes((cur) => merge(cur, [n]));
        reload(); // money arrived: balances and history changed
      },
      onState: setStream,
    }, ctl.signal);
    return () => ctl.abort();
  }, [session, reload]);

  return (
    <div className="page">
      <header>
        <strong>FinCore</strong>
        <span className={`live ${stream}`} title="Live notifications">{stream === "live" ? "● Live" : stream === "stopped" ? "○ Offline" : "○ Connecting…"}</span>
        <span className="who">{me.name} ({me.email})</span>
        <button className="link" disabled={signingOut} onClick={() => void session.logout()}>Sign out</button>
        <button className="link" disabled={signingOut} onClick={() => void signOutEverywhere()}>Sign out everywhere</button>
      </header>
      {signOutError && <p role="alert" className="error banner">{signOutError}</p>}
      <main className="grid">
        <section>
          <Accounts session={session} accounts={accounts} selected={selected} onSelect={setSelected} onOpened={reload} />
          <SendMoney session={session} accounts={accounts} onSent={reload} />
          {me.role === "ADMIN" && <TopUp session={session} onDone={reload} />}
        </section>
        <section>
          {selected && <History session={session} accountId={selected} version={version} />}
        </section>
        <section>
          <Notifications notes={notes} />
          <Webhooks session={session} />
          <EmailSettings session={session} />
        </section>
      </main>
    </div>
  );
}

/** Newest first, each notification once (the stream delivers at least once). */
export function merge(cur: Notification[], more: Notification[]): Notification[] {
  const byId = new Map(cur.map((n) => [n.notification_id, n]));
  for (const n of more) byId.set(n.notification_id, n);
  return [...byId.values()].sort((a, b) => (a.created_at < b.created_at ? 1 : a.created_at > b.created_at ? -1 : 0));
}
