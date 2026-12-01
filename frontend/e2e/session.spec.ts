// Sign-in and sign-out in a real browser against the real stack: the cases
// where a tab and the server can disagree about a session.
import { expect, test, type BrowserContext, type Page } from "@playwright/test";

const env = (k: string) => {
  const v = process.env[k];
  if (!v) throw new Error(`${k} is not set: run devops/scripts/web-check.sh`);
  return v;
};

async function signIn(page: Page): Promise<void> {
  await page.goto("/");
  await page.getByLabel("Email").fill(env("DAVE_EMAIL"));
  await page.getByLabel("Password").fill(env("DAVE_PASSWORD"));
  await page.getByRole("button", { name: "Sign in" }).click();
  await signedIn(page);
}

async function signedIn(page: Page): Promise<void> {
  await expect(page.getByRole("button", { name: "Sign out everywhere" })).toBeVisible();
  await expect(page.getByTitle("Live notifications")).toHaveText("● Live");
}

const signInForm = (page: Page) => page.getByRole("button", { name: "Sign in" });

/** The access token the page sends with its next API request. */
function nextAccessToken(page: Page): Promise<string> {
  return new Promise((resolve) => {
    page.on("request", (r) => {
      const h = r.headers().authorization;
      if (h?.startsWith("Bearer ") && r.url().includes("/api/v1/")) resolve(h.slice(7));
    });
  });
}

const refreshToken = (page: Page) => page.evaluate(() => sessionStorage.getItem("fincore.refresh"));

test.describe.serial("sessions in a real browser", () => {
  let other: BrowserContext; // a second device, signed in all along
  let otherPage: Page;

  test.beforeAll(async ({ browser }) => {
    other = await browser.newContext();
    otherPage = await other.newPage();
    await signIn(otherPage);
  });

  test.afterAll(async () => {
    await other.close();
  });

  test("a refresh whose answer is lost, then a reload, keeps every session", async ({ page }) => {
    await signIn(page);
    // The next refresh reaches the server (which rotates the token) but its
    // answer never reaches the page, as when the page reloads mid-request.
    let lost = false;
    await page.route("**/api/v1/auth/refresh", async (route) => {
      await route.fetch();
      lost = true;
      await route.abort("connectionreset");
    });
    await page.reload();
    await expect(page.getByRole("button", { name: "Try again" })).toBeVisible();
    expect(lost).toBe(true);
    await page.unroute("**/api/v1/auth/refresh");
    await page.reload(); // retries with the token whose answer was lost
    await signedIn(page);
    await otherPage.reload(); // the other device was not signed out as a theft
    await signedIn(otherPage);
  });

  test("a duplicated tab asks to sign in and leaves the original signed in", async ({ context, page }) => {
    await signIn(page);
    const copied = await page.evaluate(() => JSON.stringify(Object.entries(sessionStorage)));
    // What the browser's "Duplicate tab" does: a new tab with a copy of
    // sessionStorage, while the original stays open.
    const copy = await context.newPage();
    await copy.addInitScript((entries: string) => {
      if (sessionStorage.length === 0) for (const [k, v] of JSON.parse(entries) as [string, string][]) sessionStorage.setItem(k, v);
    }, copied);
    await copy.goto("/");
    await expect(copy.getByText("This tab is a copy of another signed-in tab")).toBeVisible();
    await expect(signInForm(copy)).toBeVisible();
    // The original keeps working, now and after a reload.
    await page.reload();
    await signedIn(page);
    // The copy can sign in on its own; both tabs then work.
    await copy.getByLabel("Email").fill(env("DAVE_EMAIL"));
    await copy.getByLabel("Password").fill(env("DAVE_PASSWORD"));
    await signInForm(copy).click();
    await signedIn(copy);
    await page.reload();
    await signedIn(page);
    await otherPage.reload();
    await signedIn(otherPage);
  });

  test("signing out ends the tab's tokens at once, and only that session", async ({ page, request }) => {
    const access = nextAccessToken(page);
    await signIn(page);
    const token = await access;
    const refresh = await refreshToken(page);
    expect((await request.get("/api/v1/me", { headers: { Authorization: `Bearer ${token}` } })).status()).toBe(200);

    await page.getByRole("button", { name: "Sign out", exact: true }).click();
    await expect(signInForm(page)).toBeVisible();
    expect(await refreshToken(page)).toBeNull();
    await expect.poll(async () =>
      (await request.get("/api/v1/me", { headers: { Authorization: `Bearer ${token}` } })).status()).toBe(401);
    const r = await request.post("/api/v1/auth/refresh", { data: { refresh_token: refresh } });
    expect(r.status()).toBe(401);
    await page.reload();
    await expect(signInForm(page)).toBeVisible(); // nothing to resume

    await otherPage.reload();
    await signedIn(otherPage);
  });

  test("an unreachable server on reload offers a retry, not the sign-in form", async ({ page }) => {
    await signIn(page);
    await page.route("**/api/v1/auth/refresh", (route) => route.abort("internetdisconnected"));
    await page.reload();
    await expect(page.getByRole("button", { name: "Try again" })).toBeVisible();
    await expect(page.getByLabel("Password")).toHaveCount(0);
    await page.unroute("**/api/v1/auth/refresh");
    await page.getByRole("button", { name: "Try again" }).click();
    await signedIn(page);
  });

  test("signing out everywhere ends the other device too", async ({ page }) => {
    await signIn(page);
    await page.getByRole("button", { name: "Sign out everywhere" }).click();
    await expect(signInForm(page)).toBeVisible();
    // The other device's open dashboard is signed out without a reload: its
    // live stream re-checks the token every 15 s and ends.
    await expect(signInForm(otherPage)).toBeVisible({ timeout: 25_000 });
    await otherPage.reload();
    await expect(signInForm(otherPage)).toBeVisible(); // nothing to resume
  });
});
