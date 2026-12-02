// Sign-in and sign-out edge cases: races with refreshes and in-flight
// requests, an unreachable server, and a duplicated browser tab.
import { ApiError, Session, type TabChannel } from "./api";

function memoryStore(init: Record<string, string> = {}) {
  const m = new Map(Object.entries(init));
  return { getItem: (k: string) => m.get(k) ?? null, setItem: (k: string, v: string) => void m.set(k, v), removeItem: (k: string) => void m.delete(k), m };
}

const json = (status: number, body: unknown) => new Response(JSON.stringify(body), { status });
const noContent = () => new Response(null, { status: 204 });
const pathOf = (url: string | URL | Request) => String(url);
const auth = (init?: RequestInit) => (init?.headers as Record<string, string> | undefined)?.Authorization;

/** A promise and the function that settles it. */
function gate<T>() {
  let open!: (v: T) => void;
  const p = new Promise<T>((r) => (open = r));
  return { p, open };
}

const noTabs = () => null;

describe("sign-out", () => {
  it("a refresh that answers after sign-out does not sign the tab back in", async () => {
    const answer = gate<Response>();
    const http = vi.fn(async (url: string | URL | Request) => {
      if (pathOf(url).endsWith("/auth/refresh")) return answer.p;
      return noContent();
    });
    const store = memoryStore({ "fincore.refresh": "r0" });
    const s = new Session(http, store, noTabs);
    const pending = s.token().catch((e: unknown) => e);
    await s.logout();
    answer.open(json(200, { access_token: "a-late", refresh_token: "r-late" }));
    const got = await pending;
    expect(got).toBeInstanceOf(ApiError);
    expect(store.m.has("fincore.refresh")).toBe(false);
    expect(s.canResume).toBe(false);
    await expect(s.token()).rejects.toMatchObject({ code: "NOT_SIGNED_IN" });
  });

  it("a request from before sign-out is never retried with the next user's token", async () => {
    const firstAnswer = gate<Response>();
    const sent: string[] = [];
    const http = vi.fn(async (url: string | URL | Request, init?: RequestInit) => {
      const p = pathOf(url);
      if (p.endsWith("/auth/login")) {
        const { email } = JSON.parse(String(init?.body)) as { email: string };
        return json(200, { access_token: "access-" + email, refresh_token: "refresh-" + email });
      }
      if (p.endsWith("/auth/logout")) return noContent();
      if (p.endsWith("/auth/refresh")) return json(401, { error: { code: "INVALID_REFRESH_TOKEN", message: "no" } });
      sent.push(`${init?.method ?? "GET"} ${p} as ${auth(init) ?? "nobody"}`);
      if (auth(init) === "Bearer access-alice") return firstAnswer.p;
      return json(201, { payment_id: "p-as-bob" });
    });
    const s = new Session(http, memoryStore(), noTabs);
    await s.login("alice", "pw");
    const alicePayment = s.request("POST", "/api/v1/payments", { amount: "10.00" }, { "Idempotency-Key": "k1" }).catch((e: unknown) => e);
    await vi.waitFor(() => expect(sent).toHaveLength(1));
    await s.logout();
    await s.login("bob", "pw");
    firstAnswer.open(json(401, { error: { code: "UNAUTHENTICATED", message: "signed out" } }));
    const result = await alicePayment;
    expect(result).toMatchObject({ code: "NOT_SIGNED_IN" });
    expect(sent).toEqual(["POST /api/v1/payments as Bearer access-alice"]);
  });

  it("signs out of the tab at once, even when the server cannot be reached", async () => {
    const http = vi.fn(async (url: string | URL | Request) => {
      if (pathOf(url).endsWith("/auth/login")) return json(200, { access_token: "a", refresh_token: "r" });
      throw new TypeError("Failed to fetch");
    });
    const store = memoryStore();
    const s = new Session(http, store, noTabs);
    await s.login("a@b.c", "pw");
    const ended = vi.fn();
    s.onEnded(ended);
    await expect(s.logout()).resolves.toBeUndefined();
    expect(ended).toHaveBeenCalledOnce();
    expect(store.m.has("fincore.refresh")).toBe(false);
  });

  it("revokes the refresh token it held, even when sign-out raced a refresh", async () => {
    const answer = gate<Response>();
    const revoked: string[] = [];
    const http = vi.fn(async (url: string | URL | Request, init?: RequestInit) => {
      const p = pathOf(url);
      if (p.endsWith("/auth/refresh")) return answer.p;
      if (p.endsWith("/auth/logout")) {
        revoked.push((JSON.parse(String(init?.body)) as { refresh_token: string }).refresh_token);
        return noContent();
      }
      return noContent();
    });
    const s = new Session(http, memoryStore({ "fincore.refresh": "r0" }), noTabs);
    const pending = s.token().catch(() => undefined);
    await s.logout();
    answer.open(json(200, { access_token: "a1", refresh_token: "r1" }));
    await pending;
    // The server ends the whole session for either token; the one the tab
    // held when the user signed out is enough.
    expect(revoked).toEqual(["r0"]);
  });

  it("'sign out everywhere' that fails keeps the session and says so", async () => {
    const http = vi.fn(async (url: string | URL | Request) => {
      const p = pathOf(url);
      if (p.endsWith("/auth/login")) return json(200, { access_token: "a", refresh_token: "r" });
      if (p.endsWith("/auth/logout-all")) return json(503, { error: { code: "UNAVAILABLE", message: "Try again." } });
      return noContent();
    });
    const store = memoryStore();
    const s = new Session(http, store, noTabs);
    await s.login("a@b.c", "pw");
    const ended = vi.fn();
    s.onEnded(ended);
    await expect(s.logout(true)).rejects.toMatchObject({ status: 503 });
    expect(ended).not.toHaveBeenCalled();
    expect(store.m.get("fincore.refresh")).toBe("r");
  });

  it("'sign out everywhere' ends the tab once the server confirms", async () => {
    const http = vi.fn(async (url: string | URL | Request) =>
      pathOf(url).endsWith("/auth/login") ? json(200, { access_token: "a", refresh_token: "r" }) : noContent());
    const store = memoryStore();
    const s = new Session(http, store, noTabs);
    await s.login("a@b.c", "pw");
    await s.logout(true);
    expect(store.m.has("fincore.refresh")).toBe(false);
  });

  it("signing out twice sends one revocation and ends once", async () => {
    const http = vi.fn(async (url: string | URL | Request) =>
      pathOf(url).endsWith("/auth/login") ? json(200, { access_token: "a", refresh_token: "r" }) : noContent());
    const s = new Session(http, memoryStore(), noTabs);
    await s.login("a@b.c", "pw");
    const ended = vi.fn();
    s.onEnded(ended);
    await Promise.all([s.logout(), s.logout()]);
    expect(ended).toHaveBeenCalledOnce();
    expect(http.mock.calls.filter(([u]) => pathOf(u).endsWith("/auth/logout"))).toHaveLength(1);
  });
});

describe("sign-in", () => {
  it("a sign-in that answers after the user gave up is not kept", async () => {
    const answer = gate<Response>();
    const http = vi.fn(async (url: string | URL | Request) =>
      pathOf(url).endsWith("/auth/login") ? answer.p : noContent());
    const store = memoryStore();
    const s = new Session(http, store, noTabs);
    const pending = s.login("a@b.c", "pw").catch((e: unknown) => e);
    await s.logout();
    answer.open(json(200, { access_token: "a", refresh_token: "r" }));
    expect(await pending).toMatchObject({ code: "NOT_SIGNED_IN" });
    expect(store.m.has("fincore.refresh")).toBe(false);
  });

  it("signing in replaces, and revokes, a session the tab still held", async () => {
    const revoked: string[] = [];
    const http = vi.fn(async (url: string | URL | Request, init?: RequestInit) => {
      const p = pathOf(url);
      if (p.endsWith("/auth/login")) return json(200, { access_token: "a2", refresh_token: "r2" });
      if (p.endsWith("/auth/logout")) revoked.push((JSON.parse(String(init?.body)) as { refresh_token: string }).refresh_token);
      return noContent();
    });
    const store = memoryStore({ "fincore.refresh": "r-old" });
    const s = new Session(http, store, noTabs);
    await s.login("a@b.c", "pw");
    expect(store.m.get("fincore.refresh")).toBe("r2");
    await vi.waitFor(() => expect(revoked).toEqual(["r-old"]));
  });
});

describe("duplicated tab", () => {
  // Duplicating a browser tab copies its sessionStorage, refresh token
  // included. Two tabs refreshing with one token look like theft to the
  // server, which ends every session of the user.
  function channelPair(): [() => TabChannel, () => TabChannel, () => void] {
    const name = "fincore.test." + Math.random();
    const opened: BroadcastChannel[] = [];
    const make = () => {
      const c = new BroadcastChannel(name);
      opened.push(c);
      return c;
    };
    return [make, make, () => opened.forEach((c) => c.close())];
  }

  it("the copy starts signed out instead of using the original's token", async () => {
    const [tabA, tabB, close] = channelPair();
    try {
      const http = vi.fn(async (url: string | URL | Request) =>
        pathOf(url).endsWith("/auth/login") ? json(200, { access_token: "a", refresh_token: "r-original" }) : noContent());
      const storeA = memoryStore();
      const original = new Session(http, storeA, tabA);
      await original.login("a@b.c", "pw");

      const storeB = memoryStore(Object.fromEntries(storeA.m)); // what "Duplicate tab" does
      const copy = new Session(http, storeB, tabB);
      expect(await copy.claim()).toBe(false);
      expect(copy.canResume).toBe(false);
      expect(storeB.m.has("fincore.refresh")).toBe(false);
      expect(http.mock.calls.some(([u]) => pathOf(u).endsWith("/auth/refresh"))).toBe(false);
      // The original is untouched.
      expect(storeA.m.get("fincore.refresh")).toBe("r-original");
      expect(await original.claim()).toBe(true);
    } finally {
      close();
    }
  });

  it("a reloaded tab (no other holder alive) keeps its session", async () => {
    const [tabA, , close] = channelPair();
    try {
      const store = memoryStore({ "fincore.refresh": "r", "fincore.holder": "gone-page" });
      const s = new Session(vi.fn(), store, tabA);
      expect(await s.claim()).toBe(true);
      expect(s.canResume).toBe(true);
    } finally {
      close();
    }
  });

  it("the copy is detected even after the original refreshed", async () => {
    const [tabA, tabB, close] = channelPair();
    try {
      let n = 0;
      const http = vi.fn(async (url: string | URL | Request) => {
        const p = pathOf(url);
        if (p.endsWith("/auth/login") || p.endsWith("/auth/refresh")) return json(200, { access_token: "a" + n, refresh_token: "r" + n++ });
        return noContent();
      });
      const storeA = memoryStore();
      const original = new Session(http, storeA, tabA);
      await original.login("a@b.c", "pw");
      const storeB = memoryStore(Object.fromEntries(storeA.m));
      await original.refresh(); // the copy now holds a spent token
      const copy = new Session(http, storeB, tabB);
      expect(await copy.claim()).toBe(false);
    } finally {
      close();
    }
  });
});
