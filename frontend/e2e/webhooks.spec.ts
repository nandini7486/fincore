// Webhooks in a real browser against the real stack (ADR 0016). web-check.sh
// gives carol a webhook whose deliveries were refused on connect (it points
// inside the network), so her delivery log has real entries.
import { expect, test } from "@playwright/test";

const env = (k: string) => {
  const v = process.env[k];
  if (!v) throw new Error(`${k} is not set: run devops/scripts/web-check.sh`);
  return v;
};

test("a merchant reads real deliveries, rotates a secret and adds a webhook", async ({ page }) => {
  await page.goto("/");
  await page.getByLabel("Email").fill(env("CAROL_EMAIL"));
  await page.getByLabel("Password").fill(env("CAROL_PASSWORD"));
  await page.getByRole("button", { name: "Sign in" }).click();
  const panel = page.getByLabel("Webhooks");
  await expect(panel.getByRole("heading", { name: "Webhooks" })).toBeVisible();

  // The deliveries refused on connect are listed, still being retried.
  await panel.getByRole("button", { name: "Deliveries" }).first().click();
  const rows = panel.locator("tbody tr");
  await expect(rows.first()).toBeVisible();
  expect(await rows.count()).toBeGreaterThanOrEqual(4);
  await expect(rows.first()).toContainText("topup.succeeded (credit)");
  await expect(rows.first()).toContainText("Retrying");
  await expect(rows.first()).toContainText("not allowed");

  // Rotating shows a new secret once.
  await panel.getByRole("button", { name: "Rotate secret" }).first().click();
  await expect(panel.getByTestId("webhook-secret")).toHaveText(/^whsec_[A-Za-z0-9_-]{43}$/);
  await expect(panel.getByRole("status")).toContainText("previous secret keeps signing for 24 hours");
  await panel.getByRole("button", { name: "I have saved it" }).click();

  // An internal address is refused with the API's reason; a public one is added.
  await panel.getByLabel("URL").fill("https://169.254.169.254/latest/meta-data/");
  await panel.getByRole("button", { name: "Add webhook" }).click();
  await expect(panel.getByRole("alert")).toContainText("private, loopback or reserved");
  await panel.getByLabel("URL").fill("https://shop.example.com/fincore");
  await panel.getByRole("button", { name: "Add webhook" }).click();
  await expect(panel.getByTestId("webhook-secret")).toHaveText(/^whsec_/);
  // The URL shows in the secret box and in the list; the list is what counts.
  await expect(panel.getByRole("listitem").filter({ hasText: "https://shop.example.com/fincore" })).toHaveCount(1);
});
