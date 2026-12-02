import { useEffect, useState } from "react";
import { Dashboard } from "./components/Dashboard";
import { Login } from "./components/Login";
import { api, ApiError, type Me, type Session } from "./lib/api";

type Resumed =
  | { phase: "ready"; me: Me | null; notice: string | null }
  | { phase: "offline" };

// Resumes the tab's session after a reload. Only a refused session leads to
// the sign-in form; a network failure offers a retry instead, so a blip does
// not ask for the password (and start a second session).
async function resumeSession(session: Session): Promise<Resumed> {
  if (!(await session.claim())) {
    return { phase: "ready", me: null, notice: "This tab is a copy of another signed-in tab. Sign in to use it separately." };
  }
  try {
    return { phase: "ready", me: await api.me(session), notice: null };
  } catch (e) {
    if (e instanceof ApiError && e.status === 401) {
      const notice = e.code === "REFRESH_TOKEN_REUSED" ? e.message : "Your session has ended. Please sign in again.";
      return { phase: "ready", me: null, notice };
    }
    return { phase: "offline" };
  }
}

export function App({ session }: { session: Session }) {
  const [me, setMe] = useState<Me | null>(null);
  const [phase, setPhase] = useState<"resuming" | "offline" | "ready">(session.canResume ? "resuming" : "ready");
  const [notice, setNotice] = useState<string | null>(null);

  function apply(r: Resumed) {
    if (r.phase === "ready") {
      setMe(r.me);
      setNotice(r.notice);
    }
    setPhase(r.phase);
  }

  useEffect(() => {
    const unsubscribe = session.onEnded(() => setMe(null));
    if (session.canResume) void resumeSession(session).then(apply);
    return unsubscribe;
  }, [session]);

  if (phase === "resuming") return <p className="centre">Loading…</p>;
  if (phase === "offline") {
    return (
      <main className="centre">
        <div className="card login">
          <p role="alert" className="error">Could not reach FinCore. Check your connection.</p>
          <button onClick={() => { setPhase("resuming"); void resumeSession(session).then(apply); }}>Try again</button>
        </div>
      </main>
    );
  }
  if (!me) {
    return <Login session={session} notice={notice} onSignedIn={(m) => { setNotice(null); setMe(m); }} />;
  }
  return <Dashboard session={session} me={me} />;
}
