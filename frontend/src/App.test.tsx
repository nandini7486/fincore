import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { App } from "./App";
import { Session } from "./lib/api";

const ALICE_ACCT = "11111111-1111-4111-8111-111111111111";
const BOB_ACCT = "22222222-2222-4222-8222-222222222222";

// A small fake of the FinCore API, enough for the dashboard.
function fakeApi() {
  const state = {
    balance: "500.00",
    payments: [] as { key: string; body: Record<string, string> }[],
    payResponses: [] as Response[], // scripted answers to POST /payments, then 201
    streamPush: null as ((s: string) => void) | null,
    refreshes: 0,
    listed: [] as unknown[], // what GET /notifications returns
    logoutAll: null as Response | null, // scripted answer to POST /auth/logout-all
    refreshAnswer: null as (() => Response | Promise<Response>) | null, // scripted answer to POST /auth/refresh
  };
  const json = (status: number, body: unknown) => new Response(JSON.stringify(body), { status });
  const http = vi.fn(async (url: string | URL | Request, init?: RequestInit) => {
    const path = String(url);
    const method = init?.method ?? "GET";
    const headers = (init?.headers ?? {}) as Record<string, string>;
    if (path === "/api/v1/auth/login") {
      const b = JSON.parse(String(init?.body)) as { password: string };
      return b.password === "right password"
        ? json(200, { access_token: "a1", refresh_token: "r1" })
        : json(401, { error: { code: "INVALID_CREDENTIALS", message: "Email or password is incorrect." } });
    }
    if (path === "/api/v1/auth/logout") return new Response(null, { status: 204 });
    if (path === "/api/v1/auth/logout-all") return state.logoutAll ?? new Response(null, { status: 204 });
    if (path === "/api/v1/auth/refresh") {
      state.refreshes++;
      if (state.refreshAnswer) return state.refreshAnswer();
      return json(200, { access_token: "a" + state.refreshes, refresh_token: "r" + state.refreshes });
    }
    if (path === "/api/v1/me") return json(200, { user_id: "u1", name: "Alice", email: "alice@example.com", role: "USER" });
    if (path === "/api/v1/accounts") return json(200, { accounts: [{ account_id: ALICE_ACCT, currency: "INR", balance: state.balance, status: "ACTIVE" }] });
    if (path.startsWith("/api/v1/accounts/") && path.includes("/payments")) return json(200, { payments: [], next_cursor: null });
    if (path.startsWith("/api/v1/notifications?")) return json(200, { notifications: state.listed });
    if (path === "/api/v1/webhooks") return json(200, { webhooks: [] });
    if (path === "/api/v1/me/preferences") return json(200, { email_receipts: true });
    if (path === "/api/v1/notifications/stream") {
      const stream = new ReadableStream<Uint8Array>({
        start(c) {
          state.streamPush = (s) => c.enqueue(new TextEncoder().encode(s));
          init?.signal?.addEventListener("abort", () => c.error(new DOMException("aborted", "AbortError")));
        },
      });
      return new Response(stream, { status: 200 });
    }
    if (path === "/api/v1/payments" && method === "POST") {
      state.payments.push({ key: headers["Idempotency-Key"] ?? "", body: JSON.parse(String(init?.body)) as Record<string, string> });
      const scripted = state.payResponses.shift();
      if (scripted) return scripted;
      return json(201, { payment_id: "p1", type: "TRANSFER", amount: "250.50", status: "SUCCESS" });
    }
    return json(404, { error: { code: "NOT_FOUND", message: "no route " + path } });
  });
  return { http, state, json };
}

function memoryStore() {
  const m = new Map<string, string>();
  return { getItem: (k: string) => m.get(k) ?? null, setItem: (k: string, v: string) => void m.set(k, v), removeItem: (k: string) => void m.delete(k), m };
}

async function signIn(user: ReturnType<typeof userEvent.setup>, password = "right password") {
  await user.clear(screen.getByLabelText("Email"));
  await user.type(screen.getByLabelText("Email"), "alice@example.com");
  await user.type(screen.getByLabelText("Password"), password);
  await user.click(screen.getByRole("button", { name: "Sign in" }));
}

it("refuses a wrong password, then signs in and shows the balance", async () => {
  const { http } = fakeApi();
  const user = userEvent.setup();
  render(<App session={new Session(http, memoryStore())} />);
  await signIn(user, "wrong password");
  expect(await screen.findByRole("alert")).toHaveTextContent("Email or password is incorrect.");
  await user.clear(screen.getByLabelText("Password"));
  await signIn(user);
  expect(await screen.findByTestId(`balance-${ALICE_ACCT}`)).toHaveTextContent("₹500.00");
  await waitFor(() => expect(screen.getByTitle("Live notifications")).toHaveTextContent("Live"));
});

it("sends money with one Idempotency-Key across retries, and a new key for the next payment", async () => {
  const api = fakeApi();
  api.state.payResponses.push(
    api.json(503, { error: { code: "SERVICE_BUSY", message: "The system is busy." } }),
  );
  const user = userEvent.setup();
  render(<App session={new Session(api.http, memoryStore())} />);
  await signIn(user);
  const form = await screen.findByRole("form", { name: "Send money" });
  const send = within(form).getByRole("button", { name: "Send" });

  await user.type(within(form).getByLabelText("To account ID"), BOB_ACCT);
  await user.type(within(form).getByLabelText("Amount (₹)"), "1.005");
  expect(send).toBeDisabled(); // three decimals: the API would refuse it
  await user.clear(within(form).getByLabelText("Amount (₹)"));
  await user.type(within(form).getByLabelText("Amount (₹)"), "250.5");

  await user.click(send);
  expect(await within(form).findByRole("alert")).toHaveTextContent("retry safely");
  await user.click(send); // retry after the 503
  expect(await within(form).findByRole("status")).toHaveTextContent("Sent ₹250.50.");

  await user.type(within(form).getByLabelText("Amount (₹)"), "1");
  await user.click(send); // a new payment
  await waitFor(() => expect(api.state.payments).toHaveLength(3));
  const [first, retry, next] = api.state.payments;
  expect(retry?.key).toBe(first?.key);
  expect(next?.key).not.toBe(first?.key);
  expect(first?.body).toEqual({ sender_account_id: ALICE_ACCT, receiver_account_id: BOB_ACCT, amount: "250.50", currency: "INR" });
});

it("shows a business-rule failure and uses a new key afterwards", async () => {
  const api = fakeApi();
  api.state.payResponses.push(api.json(422, { error: { code: "INSUFFICIENT_FUNDS", message: "Sender account has insufficient funds.", payment_id: "pf" } }));
  const user = userEvent.setup();
  render(<App session={new Session(api.http, memoryStore())} />);
  await signIn(user);
  const form = await screen.findByRole("form", { name: "Send money" });
  await user.type(within(form).getByLabelText("To account ID"), BOB_ACCT);
  await user.type(within(form).getByLabelText("Amount (₹)"), "9999");
  await user.click(within(form).getByRole("button", { name: "Send" }));
  expect(await within(form).findByRole("alert")).toHaveTextContent("Sender account has insufficient funds.");
  await user.click(within(form).getByRole("button", { name: "Send" }));
  await waitFor(() => expect(api.state.payments).toHaveLength(2));
  expect(api.state.payments[1]?.key).not.toBe(api.state.payments[0]?.key); // decided: a retry is a new payment
});

it("shows a live notification once and reloads the balance", async () => {
  const api = fakeApi();
  const user = userEvent.setup();
  render(<App session={new Session(api.http, memoryStore())} />);
  await signIn(user);
  await waitFor(() => expect(api.state.streamPush).not.toBeNull());
  api.state.balance = "600.00";
  const ev = 'id: c1\nevent: notification\ndata: {"notification_id":"n1","message":"You received ₹100.00 from Bob.","payment_id":"p","created_at":"2026-12-01T10:00:00Z"}\n\n';
  api.state.streamPush?.(ev + ev); // delivered twice: shown once
  const list = await screen.findByRole("list", { name: "Notifications" });
  expect(await within(list).findByText("You received ₹100.00 from Bob.")).toBeInTheDocument();
  expect(within(list).getAllByRole("listitem")).toHaveLength(1);
  await waitFor(() => expect(screen.getByTestId(`balance-${ALICE_ACCT}`)).toHaveTextContent("₹600.00"));
});

it("signs out and forgets the refresh token", async () => {
  const api = fakeApi();
  const store = memoryStore();
  const user = userEvent.setup();
  render(<App session={new Session(api.http, store)} />);
  await signIn(user);
  await screen.findByTestId(`balance-${ALICE_ACCT}`);
  expect(store.m.has("fincore.refresh")).toBe(true);
  await user.click(screen.getByRole("button", { name: "Sign out" }));
  expect(await screen.findByRole("button", { name: "Sign in" })).toBeInTheDocument();
  expect(store.m.has("fincore.refresh")).toBe(false);
});

it("shows a notification once when both the list and the stream deliver it", async () => {
  // On connect the stream re-sends the last minute, which the list already loaded.
  const api = fakeApi();
  const n = { notification_id: "n7", message: "You received ₹7.00 from Bob.", payment_id: "p", created_at: "2026-12-01T10:00:00Z" };
  api.state.listed = [n];
  const user = userEvent.setup();
  render(<App session={new Session(api.http, memoryStore())} />);
  await signIn(user);
  const list = await screen.findByRole("list", { name: "Notifications" });
  await within(list).findByText(n.message);
  await waitFor(() => expect(api.state.streamPush).not.toBeNull());
  api.state.streamPush?.(`id: c7\nevent: notification\ndata: ${JSON.stringify(n)}\n\n`);
  await new Promise((r) => setTimeout(r, 100));
  expect(within(list).getAllByRole("listitem")).toHaveLength(1);
});

const noTabs = () => null;

it("after a reload, a network failure offers a retry instead of the sign-in form", async () => {
  const api = fakeApi();
  const store = memoryStore();
  store.m.set("fincore.refresh", "r0");
  api.state.refreshAnswer = () => Promise.reject(new TypeError("Failed to fetch"));
  const user = userEvent.setup();
  render(<App session={new Session(api.http, store, noTabs)} />);
  expect(await screen.findByRole("button", { name: "Try again" })).toBeInTheDocument();
  expect(screen.queryByLabelText("Password")).not.toBeInTheDocument();
  expect(store.m.get("fincore.refresh")).toBe("r0"); // still held: nothing was refused
  api.state.refreshAnswer = null; // the network is back
  await user.click(screen.getByRole("button", { name: "Try again" }));
  expect(await screen.findByTestId(`balance-${ALICE_ACCT}`)).toBeInTheDocument();
});

it("after a reload, a refused session asks to sign in and says why", async () => {
  const api = fakeApi();
  const store = memoryStore();
  store.m.set("fincore.refresh", "r0");
  api.state.refreshAnswer = () => api.json(401, { error: { code: "REFRESH_TOKEN_REUSED", message: "This refresh token was already used. The session has been ended; log in again." } });
  render(<App session={new Session(api.http, store, noTabs)} />);
  expect(await screen.findByText(/already used/)).toBeInTheDocument();
  expect(screen.getByLabelText("Password")).toBeInTheDocument();
  expect(store.m.has("fincore.refresh")).toBe(false);
});

it("'Sign out everywhere' that fails says so and stays signed in", async () => {
  const api = fakeApi();
  api.state.logoutAll = api.json(503, { error: { code: "UNAVAILABLE", message: "Service unavailable." } });
  const user = userEvent.setup();
  render(<App session={new Session(api.http, memoryStore(), noTabs)} />);
  await signIn(user);
  await screen.findByTestId(`balance-${ALICE_ACCT}`);
  await user.click(screen.getByRole("button", { name: "Sign out everywhere" }));
  expect(await screen.findByText(/Other devices are still signed in/)).toBeInTheDocument();
  expect(screen.getByTestId(`balance-${ALICE_ACCT}`)).toBeInTheDocument();
  api.state.logoutAll = null;
  await user.click(screen.getByRole("button", { name: "Sign out everywhere" }));
  expect(await screen.findByRole("button", { name: "Sign in" })).toBeInTheDocument();
});

it("sign-out stops the live stream", async () => {
  const api = fakeApi();
  const user = userEvent.setup();
  render(<App session={new Session(api.http, memoryStore(), noTabs)} />);
  await signIn(user);
  await screen.findByTestId(`balance-${ALICE_ACCT}`);
  await waitFor(() => expect(api.state.streamPush).not.toBeNull());
  const streamCall = api.http.mock.calls.find(([u]) => String(u) === "/api/v1/notifications/stream");
  const signal = streamCall?.[1]?.signal;
  expect(signal?.aborted).toBe(false);
  await user.click(screen.getByRole("button", { name: "Sign out" }));
  await screen.findByRole("button", { name: "Sign in" });
  expect(signal?.aborted).toBe(true);
});

it("a duplicated tab asks to sign in instead of spending the original's token", async () => {
  const name = "fincore.test." + Math.random();
  const channels: BroadcastChannel[] = [];
  const tabs = () => { const c = new BroadcastChannel(name); channels.push(c); return c; };
  try {
    const api = fakeApi();
    const originalStore = memoryStore();
    await new Session(api.http, originalStore, tabs).login("alice@example.com", "right password");
    const copied = memoryStore(); // what "Duplicate tab" does to sessionStorage
    for (const [k, v] of originalStore.m) copied.m.set(k, v);
    render(<App session={new Session(api.http, copied, tabs)} />);
    expect(await screen.findByText(/copy of another signed-in tab/)).toBeInTheDocument();
    expect(api.state.refreshes).toBe(0);
  } finally {
    channels.forEach((c) => c.close());
  }
});
