import { expect, test, type Browser, type Page } from "@playwright/test";

const env = (k: string) => {
  const v = process.env[k];
  if (!v) throw new Error(`${k} is not set: run devops/scripts/web-check.sh`);
  return v;
};

async function signIn(browser: Browser, email: string, password: string): Promise<Page> {
  const page = await (await browser.newContext()).newPage();
  await page.goto("/");
  await page.getByLabel("Email").fill(email);
  await page.getByLabel("Password").fill(password);
  await page.getByRole("button", { name: "Sign in" }).click();
  await expect(page.getByTitle("Live notifications")).toHaveText("● Live");
  return page;
}

const balance = (page: Page, account: string) => page.getByTestId(`balance-${account}`);

test.describe.serial("dashboard against the real stack", () => {
  let alice: Page;
  let bob: Page;

  test("both users sign in and see their balances", async ({ browser }) => {
    alice = await signIn(browser, env("ALICE_EMAIL"), env("ALICE_PASSWORD"));
    bob = await signIn(browser, env("BOB_EMAIL"), env("BOB_PASSWORD"));
    await expect(balance(alice, env("ALICE_ACCT"))).toHaveText("₹1,000.00");
    await expect(balance(bob, env("BOB_ACCT"))).toHaveText("₹0.00");
  });

  test("a payment reaches the receiver live, without a reload", async () => {
    const form = alice.getByRole("form", { name: "Send money" });
    await form.getByLabel("To account ID").fill(env("BOB_ACCT"));
    await form.getByLabel("Amount (₹)").fill("250.5");
    await form.getByRole("button", { name: "Send" }).click();
    await expect(form.getByRole("status")).toHaveText("Sent ₹250.50.");
    await expect(balance(alice, env("ALICE_ACCT"))).toHaveText("₹749.50");

    const notes = bob.getByRole("list", { name: "Notifications" });
    await expect(notes.getByText("You received ₹250.50 from Alice.")).toBeVisible({ timeout: 5000 });
    await expect(balance(bob, env("BOB_ACCT"))).toHaveText("₹250.50");
    await expect(bob.getByRole("cell", { name: "+₹250.50" })).toBeVisible();
  });

  test("a refused payment shows the reason and is in the history as failed", async () => {
    const form = alice.getByRole("form", { name: "Send money" });
    await form.getByLabel("To account ID").fill(env("BOB_ACCT"));
    await form.getByLabel("Amount (₹)").fill("5000");
    await form.getByRole("button", { name: "Send" }).click();
    await expect(form.getByRole("alert")).toHaveText("Sender account has insufficient funds.");
    await expect(alice.getByText("Failed: insufficient funds")).toBeVisible();
    await expect(balance(alice, env("ALICE_ACCT"))).toHaveText("₹749.50");
  });

  test("a reload keeps the tab signed in; signing out everywhere ends it", async () => {
    await bob.reload();
    await expect(balance(bob, env("BOB_ACCT"))).toHaveText("₹250.50");
    await expect(bob.getByTitle("Live notifications")).toHaveText("● Live");
    await bob.getByRole("button", { name: "Sign out everywhere" }).click();
    await expect(bob.getByRole("button", { name: "Sign in" })).toBeVisible();
    await bob.reload();
    await expect(bob.getByRole("button", { name: "Sign in" })).toBeVisible(); // nothing to resume
  });

  test("the page is served with a strict Content Security Policy", async ({ request }) => {
    const res = await request.get("/");
    expect(res.headers()["content-security-policy"]).toContain("default-src 'self'");
    expect(res.headers()["x-frame-options"]).toBe("DENY");
  });
});
