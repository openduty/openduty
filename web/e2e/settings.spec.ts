import { test, expect } from "@playwright/test";
import { signedInAs, watchErrors } from "./helpers";

// The tests in this file share one member per browser, so within a browser they take turns.
test.describe.configure({ mode: "serial" });

// Each browser uses its own seeded member (see serve.sh), so parallel runs never see each other's contact methods.
test("add a contact method and a notification rule, then remove them", async ({ page }, info) => {
  const done = watchErrors(page);
  await signedInAs(page, `target-${info.project.name}`, "/app/settings/");
  const email = `oncall-${Date.now().toString(36)}@example.com`;

  await page.getByLabel("Type", { exact: true }).selectOption("email");
  await page.getByLabel("Address", { exact: true }).fill(email);
  await page.getByRole("button", { name: "Add", exact: true }).click();
  await expect(page.getByText("Contact method added")).toBeVisible();
  await expect(page.getByRole("button", { name: "Remove email" })).toBeVisible();
  await page.getByRole("button", { name: "Send test", exact: true }).click();
  await expect(page.getByText("Queued for delivery")).toBeVisible();

  await page.getByLabel("After (min)").fill("5");
  await page.getByRole("button", { name: "Add rule" }).click();
  await expect(page.getByText("Rule added")).toBeVisible();
  await expect(page.getByText(/After 5m/)).toBeVisible();

  await page.getByRole("button", { name: "Remove rule" }).click();
  await expect(page.getByText(/After 5m/)).toHaveCount(0);
  await page.getByRole("button", { name: "Remove email" }).click();
  await expect(page.getByRole("button", { name: "Remove email" })).toHaveCount(0);
  done();
});

test("a malformed address is refused with a reason, and nothing is added", async ({ page }, info) => {
  await signedInAs(page, `target-${info.project.name}`, "/app/settings/");
  await page.getByLabel("Type", { exact: true }).selectOption("sms");
  await page.getByLabel("Address", { exact: true }).fill("not a phone number");
  await page.getByRole("button", { name: "Add", exact: true }).click();
  await expect(page.locator('[role="alert"]:not(#__next-route-announcer__)').first()).toBeVisible();
  await expect(page.getByRole("button", { name: "Remove sms" })).toHaveCount(0);
});

test("two-factor setup shows a secret and asks for a code before turning on", async ({ page }, info) => {
  await signedInAs(page, `target-${info.project.name}`, "/app/settings/");
  // Scoped to its own card: the shift-reminder card also has a "Turn on" button once a contact method exists, and the
  // test above adds one in parallel.
  const card = page.getByRole("heading", { name: "Two-factor authentication" }).locator("xpath=ancestor::div[.//button][1]");
  await card.getByRole("button", { name: "Set up" }).click();
  const code = card.getByLabel("Code", { exact: true });
  await expect(code).toBeVisible();
  await code.fill("000000");
  await card.getByRole("button", { name: "Turn on" }).click();
  await expect(card.locator('[role="alert"]').first()).toBeVisible(); // a wrong code does not enable it
  await card.getByRole("button", { name: "Cancel" }).click();
  await expect(card.getByRole("button", { name: "Set up" })).toBeVisible();
});
