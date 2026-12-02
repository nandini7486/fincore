import { api, ApiError, Session } from "./api";

function memoryStore(init: Record<string, string> = {}) {
  const m = new Map(Object.entries(init));
  return { getItem: (k: string) => m.get(k) ?? null, setItem: (k: string, v: string) => void m.set(k, v), removeItem: (k: string) => void m.delete(k), m };
}

const json = (status: number, body: unknown) => new Response(JSON.stringify(body), { status });

describe("Session", () => {
  it("refreshes once for many concurrent 401s (refresh tokens are single use)", async () => {
    let refreshes = 0;
    let valid = "old";
    const http = vi.fn(async (url: string | URL | Request, init?: RequestInit) => {
      if (String(url).endsWith("/auth/refresh")) {
        refreshes++;
        await new Promise((r) => setTimeout(r, 10));
        valid = "new" + refreshes;
        return json(200, { access_token: valid, refresh_token: "r" + refreshes });
      }
      const auth = (init?.headers as Record<string, string>).Authorization;
      return auth === `Bearer ${valid}` ? json(200, { ok: true }) : json(401, { error: { code: "UNAUTHENTICATED", message: "no" } });
    });
    const store = memoryStore({ "fincore.refresh": "r0" });
    const s = new Session(http, store);
    const results = await Promise.all(Array.from({ length: 8 }, () => s.request<{ ok: boolean }>("GET", "/api/v1/me")));
    expect(results.every((r) => r.ok)).toBe(true);
    expect(refreshes).toBe(1);
    expect(store.m.get("fincore.refresh")).toBe("r1");
  });

  it("ends the session when the refresh token is refused", async () => {
    const http = vi.fn(async (url: string | URL | Request) =>
      String(url).endsWith("/auth/refresh")
        ? json(401, { error: { code: "REFRESH_TOKEN_REUSED", message: "reused" } })
        : json(401, { error: { code: "UNAUTHENTICATED", message: "no" } }));
    const store = memoryStore({ "fincore.refresh": "r0" });
    const s = new Session(http, store);
    const ended = vi.fn();
    s.onEnded(ended);
    await expect(s.request("GET", "/api/v1/me")).rejects.toMatchObject({ code: "REFRESH_TOKEN_REUSED" });
    expect(ended).toHaveBeenCalledOnce();
    expect(store.m.has("fincore.refresh")).toBe(false);
  });

  it("retries a payment after a refresh with the same Idempotency-Key", async () => {
    const keys: string[] = [];
    let first = true;
    const http = vi.fn(async (url: string | URL | Request, init?: RequestInit) => {
      if (String(url).endsWith("/auth/refresh")) return json(200, { access_token: "a2", refresh_token: "r2" });
      keys.push((init?.headers as Record<string, string>)["Idempotency-Key"] ?? "");
      if (first) {
        first = false;
        return json(401, { error: { code: "UNAUTHENTICATED", message: "expired" } });
      }
      return json(201, { payment_id: "p1", status: "SUCCESS" });
    });
    const s = new Session(http, memoryStore({ "fincore.refresh": "r0" }));
    const p = await api.pay(s, "key-1", "a", "b", "10.00");
    expect(p.payment_id).toBe("p1");
    expect(keys).toEqual(["key-1", "key-1"]);
  });

  it("turns error envelopes into ApiError with the payment ID of a failed payment", async () => {
    const http = vi.fn(async (url: string | URL | Request) =>
      String(url).endsWith("/auth/refresh")
        ? json(200, { access_token: "a", refresh_token: "r" })
        : json(422, { error: { code: "INSUFFICIENT_FUNDS", message: "Sender account has insufficient funds.", request_id: "req_1", payment_id: "p9" } }));
    const s = new Session(http, memoryStore({ "fincore.refresh": "r0" }));
    const err = await api.pay(s, "k", "a", "b", "1.00").catch((e: unknown) => e);
    expect(err).toBeInstanceOf(ApiError);
    expect(err).toMatchObject({ status: 422, code: "INSUFFICIENT_FUNDS", paymentId: "p9", requestId: "req_1" });
  });

  it("survives a non-JSON error page from a proxy", async () => {
    const http = vi.fn(async () => new Response("<html>502 Bad Gateway</html>", { status: 502 }));
    const s = new Session(http, memoryStore());
    await expect(s.login("a@b.c", "pw")).rejects.toMatchObject({ status: 502, code: "HTTP_502" });
  });
});
