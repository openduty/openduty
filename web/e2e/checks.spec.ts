import { test, expect } from "@playwright/test";
import { service, uniq } from "./api";
import { signedIn, watchErrors } from "./helpers";

test("create an HTTP check, pause and resume it, then delete it", async ({ page }) => {
  const done = watchErrors(page);
  const svc = await service();
  const name = uniq("check");
  await signedIn(page, "/app/checks/");

  await page.getByRole("button", { name: "New check" }).click();
  await page.getByLabel("Name", { exact: true }).fill(name);
  await page.getByLabel("Target").fill("https://example.com/health");
  await page.getByLabel("Service", { exact: true }).selectOption({ label: svc.name });
  await page.getByRole("button", { name: "Create" }).click();

  const row = page.getByRole("row").filter({ hasText: name });
  await expect(row).toBeVisible();
  await expect(row.getByText("https://example.com/health")).toBeVisible();

  await row.getByRole("button", { name: "Pause" }).click();
  await expect(row.getByText("paused", { exact: true })).toBeVisible();
  await row.getByRole("button", { name: "Resume" }).click();
  await expect(row.getByText("paused", { exact: true })).toHaveCount(0);

  page.once("dialog", (d) => void d.accept());
  await row.getByRole("button", { name: "Delete" }).click();
  await expect(page.getByText("Check deleted")).toBeVisible();
  await expect(page.getByRole("row").filter({ hasText: name })).toHaveCount(0);
  done();
});

test("a check without a target is not created", async ({ page }) => {
  const svc = await service();
  await signedIn(page, "/app/checks/");
  await page.getByRole("button", { name: "New check" }).click();
  await page.getByLabel("Name", { exact: true }).fill(uniq("nocheck"));
  await page.getByLabel("Service", { exact: true }).selectOption({ label: svc.name });
  await page.getByRole("button", { name: "Create" }).click();
  await expect(page.getByRole("dialog")).toBeVisible(); // still open: the form did not submit
});

test("the agents page explains enrolment and shows the enrol form", async ({ page }) => {
  await signedIn(page, "/app/agents/");
  await page.getByRole("button", { name: "Enrol agent" }).click();
  await expect(page.getByRole("dialog")).toBeVisible();
  await page.keyboard.press("Escape");
  await expect(page.getByRole("dialog")).toHaveCount(0);
});
