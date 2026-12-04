import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { Session } from "../lib/api";
import { Webhooks } from "./Webhooks";

const HOOK = "33333333-3333-4333-8333-333333333333";
const SECRET = "whsec_" + "s".repeat(43);
const ROTATED = "whsec_" + "r".repeat(43);

function delivery(id: string, status: "pending" | "delivered" | "failed", extra: Record<string, unknown> = {}) {
  return {
    delivery_id: id, event_type: "payment.succeeded", payment_id: "p1", direction: "credit", status, attempts: 3,
    last_status_code: status === "delivered" ? 200 : 503, last_error: null, next_attempt_at: null,
    created_at: "2026-12-04T10:00:00Z", delivered_at: null, ...extra,
  };
}

// A small fake of the webhook endpoints.
function fakeApi() {
  const state = {
    hooks: [] as { webhook_id: string; url: string; created_at: string }[],
    deliveries: [delivery("d-failed", "failed"), delivery("d-ok", "delivered")],
    page2: [delivery("d-old", "delivered")],
    calls: [] as string[],
    addAnswer: null as Response | null,
  };
  const json = (status: number, body: unknown) => new Response(JSON.stringify(body), { status });
  const http = vi.fn(async (url: string | URL | Request, init?: RequestInit) => {
    const path = String(url);
    const method = init?.method ?? "GET";
    state.calls.push(`${method} ${path}`);
    if (path === "/api/v1/auth/login") return json(200, { access_token: "a", refresh_token: "r" });
    if (path === "/api/v1/webhooks" && method === "GET") return json(200, { webhooks: state.hooks });
    if (path === "/api/v1/webhooks" && method === "POST") {
      if (state.addAnswer) return state.addAnswer;
      const { url: u } = JSON.parse(String(init?.body)) as { url: string };
      state.hooks.push({ webhook_id: HOOK, url: u, created_at: "2026-12-04T10:00:00Z" });
      return json(201, { webhook_id: HOOK, url: u, secret: SECRET, created_at: "2026-12-04T10:00:00Z" });
    }
    if (path === `/api/v1/webhooks/${HOOK}/rotate-secret`) return json(200, { webhook_id: HOOK, url: state.hooks[0]?.url ?? "", secret: ROTATED, created_at: "" });
    if (path === `/api/v1/webhooks/${HOOK}` && method === "DELETE") {
      state.hooks = [];
      return new Response(null, { status: 204 });
    }
    if (path.startsWith(`/api/v1/webhooks/${HOOK}/deliveries?`)) {
      return path.includes("cursor=c2")
        ? json(200, { deliveries: state.page2, next_cursor: null })
        : json(200, { deliveries: state.deliveries, next_cursor: "c2" });
    }
    if (path === `/api/v1/webhooks/${HOOK}/deliveries/d-failed/retry`) {
      state.deliveries[0] = delivery("d-failed", "pending", { next_attempt_at: "2026-12-04T10:05:00Z" });
      return new Response(null, { status: 202 });
    }
    return json(404, { error: { code: "NOT_FOUND", message: "no route " + path } });
  });
  return { http, state, json };
}

async function setup() {
  const api = fakeApi();
  const store = { m: new Map<string, string>(), getItem(k: string) { return this.m.get(k) ?? null; }, setItem(k: string, v: string) { this.m.set(k, v); }, removeItem(k: string) { this.m.delete(k); } };
  const session = new Session(api.http, store, () => null);
  await session.login("alice@example.com", "pw");
  const user = userEvent.setup();
  render(<Webhooks session={session} />);
  await screen.findByText("No webhooks yet.");
  return { ...api, user };
}

it("adds a webhook and shows its secret once", async () => {
  const { user, state } = await setup();
  await user.type(screen.getByLabelText("URL"), "https://shop.example.com/hooks");
  await user.click(screen.getByRole("button", { name: "Add webhook" }));
  expect(await screen.findByTestId("webhook-secret")).toHaveTextContent(SECRET);
  expect(screen.getByRole("status")).toHaveTextContent("will not be shown again");
  expect(screen.getByText("https://shop.example.com/hooks", { selector: "li > code" })).toBeInTheDocument();
  expect(screen.getByLabelText("URL")).toHaveValue("");
  await user.click(screen.getByRole("button", { name: "I have saved it" }));
  expect(screen.queryByTestId("webhook-secret")).toBeNull();
  expect(screen.queryByText(SECRET)).toBeNull(); // nowhere else on the page
  expect(state.calls.filter((c) => c === "POST /api/v1/webhooks")).toHaveLength(1);
});

it("shows why a URL was refused", async () => {
  const { user, state, json } = await setup();
  state.addAnswer = json(400, { error: { code: "INVALID_WEBHOOK_URL", message: "The URL must use https." } });
  await user.type(screen.getByLabelText("URL"), "http://shop.example.com/");
  await user.click(screen.getByRole("button", { name: "Add webhook" }));
  expect(await screen.findByRole("alert")).toHaveTextContent("The URL must use https.");
  expect(screen.queryByTestId("webhook-secret")).toBeNull();
});

it("rotates a secret and says the old one keeps working for a day", async () => {
  const { user } = await setup();
  await user.type(screen.getByLabelText("URL"), "https://shop.example.com/");
  await user.click(screen.getByRole("button", { name: "Add webhook" }));
  await user.click(await screen.findByRole("button", { name: "I have saved it" }));
  await user.click(screen.getByRole("button", { name: "Rotate secret" }));
  expect(await screen.findByTestId("webhook-secret")).toHaveTextContent(ROTATED);
  expect(screen.getByRole("status")).toHaveTextContent("previous secret keeps signing for 24 hours");
});

it("removes a webhook only after confirmation", async () => {
  const { user, state } = await setup();
  await user.type(screen.getByLabelText("URL"), "https://shop.example.com/");
  await user.click(screen.getByRole("button", { name: "Add webhook" }));
  await user.click(await screen.findByRole("button", { name: "Remove" }));
  expect(state.calls.some((c) => c.startsWith("DELETE"))).toBe(false);
  await user.click(screen.getByRole("button", { name: "Confirm remove" }));
  expect(await screen.findByText("No webhooks yet.")).toBeInTheDocument();
  expect(state.calls.filter((c) => c.startsWith("DELETE"))).toHaveLength(1);
});

it("lists deliveries, pages, and resends a failed one", async () => {
  const { user, state } = await setup();
  await user.type(screen.getByLabelText("URL"), "https://shop.example.com/");
  await user.click(screen.getByRole("button", { name: "Add webhook" }));
  await user.click(await screen.findByRole("button", { name: "Deliveries" }));
  const failed = await screen.findByTestId("delivery-d-failed");
  expect(within(failed).getByText("Failed")).toBeInTheDocument();
  expect(within(failed).getByText("HTTP 503")).toBeInTheDocument();
  expect(within(screen.getByTestId("delivery-d-ok")).queryByRole("button", { name: "Resend" })).toBeNull();

  await user.click(screen.getByRole("button", { name: "Load more" }));
  expect(await screen.findByTestId("delivery-d-old")).toBeInTheDocument();
  expect(screen.queryByRole("button", { name: "Load more" })).toBeNull();

  await user.click(within(failed).getByRole("button", { name: "Resend" }));
  await waitFor(() => expect(within(screen.getByTestId("delivery-d-failed")).getByText("Retrying")).toBeInTheDocument());
  expect(state.calls).toContain(`POST /api/v1/webhooks/${HOOK}/deliveries/d-failed/retry`);
});
