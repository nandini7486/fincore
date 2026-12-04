// Email receipts switch in a real browser against the real stack (ADR 0017).
import { expect, test } from "@playwright/test";

const env = (k: string) => {
  const v = process.env[k];
  if (!v) throw new Error(`${k} is not set: run devops/scripts/web-check.sh`);
  return v;
};

test("receipts can be turned off, and the choice is kept", async ({ page }) => {
  await page.goto("/");
  await page.getByLabel("Email").fill(env("CAROL_EMAIL"));
  await page.getByLabel("Password").fill(env("CAROL_PASSWORD"));
  await page.getByRole("button", { name: "Sign in" }).click();
  const card = page.getByLabel("Email settings");
  const box = card.getByRole("checkbox", { name: "Email me a receipt for every payment" });
  await expect(box).toBeChecked();
  await expect(card).toContainText("Security emails are always sent");

  await box.uncheck();
  await expect(box).not.toBeChecked();
  await expect(box).toBeEnabled(); // saved
  await page.reload();
  await expect(box).not.toBeChecked(); // from the server, not the page

  await box.check();
  await expect(box).toBeEnabled();
  await page.reload();
  await expect(box).toBeChecked();
});
