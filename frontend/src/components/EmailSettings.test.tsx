import { render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { Session } from "../lib/api";
import { EmailSettings } from "./EmailSettings";

// A fake of GET/PUT /api/v1/me/preferences. putAnswer, if set, answers the
// next PUT instead (a refusal).
function fakeApi(initial: boolean) {
  const state = { on: initial, puts: [] as unknown[], putAnswer: null as Response | null };
  const json = (status: number, body: unknown) => new Response(JSON.stringify(body), { status });
  const http = vi.fn(async (url: string | URL | Request, init?: RequestInit) => {
    const path = String(url);
    const method = init?.method ?? "GET";
    if (path === "/api/v1/auth/login") return json(200, { access_token: "a", refresh_token: "r" });
    if (path === "/api/v1/me/preferences" && method === "GET") return json(200, { email_receipts: state.on });
    if (path === "/api/v1/me/preferences" && method === "PUT") {
      const body: unknown = JSON.parse(String(init?.body));
      state.puts.push(body);
      if (state.putAnswer) {
        const a = state.putAnswer;
        state.putAnswer = null;
        return a;
      }
      state.on = (body as { email_receipts: boolean }).email_receipts;
      return json(200, { email_receipts: state.on });
    }
    return json(404, { error: { code: "NOT_FOUND", message: "no route " + path } });
  });
  return { http, state, json };
}

async function setup(initial = true) {
  const api = fakeApi(initial);
  const store = { m: new Map<string, string>(), getItem(k: string) { return this.m.get(k) ?? null; }, setItem(k: string, v: string) { this.m.set(k, v); }, removeItem(k: string) { this.m.delete(k); } };
  const session = new Session(api.http, store, () => null);
  await session.login("alice@example.com", "pw");
  render(<EmailSettings session={session} />);
  const box = screen.getByRole("checkbox", { name: "Email me a receipt for every payment" });
  await waitFor(() => expect(box).toBeEnabled());
  return { ...api, box, user: userEvent.setup() };
}

it("shows the saved setting and turns receipts off and on", async () => {
  const { box, user, state } = await setup(true);
  expect(box).toBeChecked();
  await user.click(box);
  await waitFor(() => expect(box).toBeEnabled());
  expect(box).not.toBeChecked();
  expect(state.on).toBe(false);
  await user.click(box);
  await waitFor(() => expect(state.on).toBe(true));
  expect(state.puts).toEqual([{ email_receipts: false }, { email_receipts: true }]);
});

it("starts unchecked when receipts are off", async () => {
  const { box } = await setup(false);
  expect(box).not.toBeChecked();
});

it("puts the switch back and says why when saving fails", async () => {
  const { box, user, state, json } = await setup(true);
  state.putAnswer = json(503, { error: { code: "DATABASE_UNAVAILABLE", message: "The database is unavailable. Try again shortly." } });
  await user.click(box);
  expect(await screen.findByRole("alert")).toHaveTextContent("The database is unavailable");
  expect(box).toBeChecked(); // back to what the server has
  expect(state.on).toBe(true);
});

it("says that security emails cannot be turned off", async () => {
  await setup();
  expect(screen.getByText(/Security emails are always sent/)).toBeInTheDocument();
  expect(screen.getAllByRole("checkbox")).toHaveLength(1); // no switch for them
});
