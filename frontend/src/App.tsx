import { useEffect, useState } from "react";
import { Dashboard } from "./components/Dashboard";
import { Login } from "./components/Login";
import { api, type Me, type Session } from "./lib/api";

export function App({ session }: { session: Session }) {
  const [me, setMe] = useState<Me | null>(null);
  const [resuming, setResuming] = useState(session.canResume);

  useEffect(() => {
    const unsubscribe = session.onEnded(() => setMe(null));
    if (session.canResume) {
      api.me(session)
        .then(setMe)
        .catch(() => setMe(null))
        .finally(() => setResuming(false));
    }
    return unsubscribe;
  }, [session]);

  if (resuming) return <p className="centre">Loading…</p>;
  if (!me) return <Login session={session} onSignedIn={setMe} />;
  return <Dashboard session={session} me={me} />;
}
