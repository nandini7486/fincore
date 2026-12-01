import { Session } from "./api";
import { followNotifications, SseParser, type SseEvent, type StreamState } from "./stream";

const enc = new TextEncoder();

function parseAll(chunks: Uint8Array[]): SseEvent[] {
  const p = new SseParser();
  return chunks.flatMap((c) => p.push(c));
}

const SAMPLE =
  'retry: 3000\n\n: keep-alive\n\nid: c1\nevent: notification\ndata: {"m":"You received ₹2,000.00"}\n\n' +
  "event: end\r\ndata: {\"reason\":\"reauthenticate\"}\r\n\r\n";

describe("SseParser", () => {
  const want: SseEvent[] = [
    { id: "c1", event: "notification", data: '{"m":"You received ₹2,000.00"}' },
    { event: "end", data: '{"reason":"reauthenticate"}' },
  ];

  it("parses a whole stream", () => {
    expect(parseAll([enc.encode(SAMPLE)])).toEqual(want);
  });

  it("gives the same events however the bytes are split (each byte alone, inside ₹ and \\r\\n)", () => {
    const bytes = enc.encode(SAMPLE);
    expect(parseAll(Array.from(bytes, (b) => Uint8Array.of(b)))).toEqual(want);
    for (let cut = 1; cut < bytes.length; cut++) {
      expect(parseAll([bytes.slice(0, cut), bytes.slice(cut)])).toEqual(want);
    }
  });

  it("joins multi-line data and ignores unknown fields", () => {
    expect(parseAll([enc.encode("event: x\ndata: a\ndata: b\nfoo: bar\n\n")])).toEqual([{ event: "x", data: "a\nb" }]);
  });
});

// A fake server: each call to fetch returns the next scripted stream.
function fakeServer(scripts: ((headers: Record<string, string>) => Response)[]) {
  const calls: Record<string, string>[] = [];
  const http = vi.fn(async (url: string | URL | Request, init?: RequestInit) => {
    const headers = (init?.headers ?? {}) as Record<string, string>;
    if (String(url).endsWith("/auth/refresh")) {
      return new Response(JSON.stringify({ access_token: "fresh", refresh_token: "r2" }), { status: 200 });
    }
    calls.push(headers);
    const next = scripts.shift();
    if (!next) {
      return new Promise<Response>((_, reject) =>
        init?.signal?.addEventListener("abort", () => reject(new DOMException("aborted", "AbortError"))));
    }
    return next(headers);
  });
  return { http, calls };
}

const sse = (text: string) => new Response(text, { status: 200 });
const note = (id: string, cursor: string) =>
  `id: ${cursor}\nevent: notification\ndata: ${JSON.stringify({ notification_id: id, message: id, payment_id: "p", created_at: "t" })}\n\n`;

function memoryStore(init: Record<string, string> = {}) {
  const m = new Map(Object.entries(init));
  return { getItem: (k: string) => m.get(k) ?? null, setItem: (k: string, v: string) => void m.set(k, v), removeItem: (k: string) => void m.delete(k) };
}

describe("followNotifications", () => {
  beforeEach(() => vi.useFakeTimers({ shouldAdvanceTime: true }));
  afterEach(() => vi.useRealTimers());

  it("resumes with Last-Event-ID, drops duplicates, and refreshes when the server asks", async () => {
    const { http, calls } = fakeServer([
      () => sse(note("n1", "c1") + note("n2", "c2")), // then the connection drops
      () => sse(note("n2", "c2") + note("n3", "c3") + 'event: end\ndata: {"reason":"reauthenticate"}\n\n'),
      () => sse(note("n4", "c4")),
    ]);
    const session = new Session(http, memoryStore({ "fincore.refresh": "r1" }));
    const got: string[] = [];
    const states: StreamState[] = [];
    const ctl = new AbortController();
    const done = followNotifications(session, { onNotification: (n) => got.push(n.notification_id), onState: (s) => states.push(s) }, ctl.signal);
    await vi.waitFor(() => expect(got).toEqual(["n1", "n2", "n3", "n4"]), { timeout: 4000 });
    ctl.abort();
    await done;

    expect(calls[1]?.["Last-Event-ID"]).toBe("c2"); // resumed after the drop
    expect(calls[2]?.["Last-Event-ID"]).toBe("c3");
    expect(calls[2]?.Authorization).toBe("Bearer fresh"); // after the requested refresh
    expect(states.at(-1)).toBe("stopped");
  });

  it("stops when the session cannot be refreshed", async () => {
    const http = vi.fn(async (url: string | URL | Request) =>
      String(url).endsWith("/auth/refresh")
        ? new Response(JSON.stringify({ error: { code: "INVALID_REFRESH_TOKEN", message: "x" } }), { status: 401 })
        : new Response("", { status: 401 }));
    const session = new Session(http, memoryStore({ "fincore.refresh": "r1" }));
    const ended = vi.fn();
    session.onEnded(ended);
    const states: StreamState[] = [];
    await followNotifications(session, { onNotification: () => {}, onState: (s) => states.push(s) }, new AbortController().signal);
    expect(ended).toHaveBeenCalled();
    expect(states.at(-1)).toBe("stopped");
  });
});
