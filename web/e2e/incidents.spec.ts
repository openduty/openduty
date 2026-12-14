import { test, expect } from "@playwright/test";
import { alert, service, uniq } from "./api";
import { signedIn, watchErrors } from "./helpers";

test("a new alert shows in the list, and opens", async ({ page }) => {
  const done = watchErrors(page);
  const svc = await service();
  const title = uniq("db down");
  await alert(svc, title);
  await signedIn(page);
  await page.getByRole("link", { name: title }).click();
  await expect(page.getByRole("heading", { name: title })).toBeVisible();
  done();
});

test("acknowledge then resolve", async ({ page }) => {
  const svc = await service();
  const title = uniq("ack me");
  const id = await alert(svc, title);
  await signedIn(page, `/app/incidents/detail/?id=${id}`);
  await page.getByRole("button", { name: "Acknowledge" }).click();
  await expect(page.getByText("Acknowledged").first()).toBeVisible();
  await expect(page.getByRole("button", { name: "Acknowledge" })).toHaveCount(0);
  await page.getByRole("button", { name: "Resolve" }).click();
  await expect(page.getByText("Resolved").first()).toBeVisible();
});

test("snooze opens a form and can be cancelled", async ({ page }) => {
  const svc = await service();
  const id = await alert(svc, uniq("snooze me"));
  await signedIn(page, `/app/incidents/detail/?id=${id}`);
  await page.getByRole("button", { name: "Snooze" }).click();
  const dlg = page.getByRole("dialog");
  await expect(dlg).toBeVisible();
  await page.keyboard.press("Escape");
  await expect(dlg).toBeHidden();
});

test("two incidents on one service: merge one into the other and undo it", async ({ page }) => {
  const svc = await service();
  const a = uniq("alpha");
  const b = uniq("beta");
  await alert(svc, a);
  const idB = await alert(svc, b);
  await signedIn(page, `/app/incidents/detail/?id=${idB}`);
  // A suggestion is only a hint: a person links the pair first, and only then can merge it.
  // Other tests share this organization, so pick the suggestion by its own title, not the first "Link" button.
  const row = page.getByRole("link", { name: a }).locator('xpath=ancestor::li[1]');
  await row.getByRole("button", { name: "Link", exact: true }).click();
  page.once("dialog", (d) => d.accept());
  const merge = page.getByRole("button", { name: /merge (this one into it|it into this one)/i }).first();
  await expect(merge).toBeVisible();
  await merge.click();
  await expect(page.getByRole("button", { name: /undo merge/i }).first()).toBeVisible();
  await page.getByRole("button", { name: /undo merge/i }).first().click();
  await expect(page.getByRole("button", { name: /undo merge/i })).toHaveCount(0);
});

test("filter tabs change what is listed", async ({ page }) => {
  const svc = await service();
  const title = uniq("filter");
  const id = await alert(svc, title);
  await signedIn(page);
  await expect(page.getByRole("link", { name: title })).toBeVisible();
  await page.getByRole("tab", { name: /resolved/i }).click();
  await expect(page.getByRole("link", { name: title })).toHaveCount(0);
  expect(id).toBeTruthy();
});
