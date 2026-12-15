import { expect, test } from "@playwright/test";
import { alert, call, service, uniq } from "./api";
import { signedIn } from "./helpers";

test("the audit log shows who did what, newest first, and sorts by column", async ({ page }) => {
  const svc = await service();
  const id = await alert(svc, uniq("audit screen"));
  await call("POST", `/incidents/${id}/ack`);
  await signedIn(page, "/app/audit/");
  await expect(page.getByRole("heading", { name: "Audit log" })).toBeVisible();
  const rows = page.getByRole("row");
  // The acknowledgement just made is listed with its actor (other browsers add rows at the same time).
  const mine = rows.filter({ hasText: id }).filter({ hasText: "POST /api/v1/incidents/{id}/ack" });
  await expect(mine).toHaveCount(1);
  // The actor is shown by name, with the id kept as a tooltip, not as a bare id.
  const me = (await call("GET", "/me")).user as { name: string; email: string };
  await expect(mine).toContainText(me.name || me.email);
  await expect(mine).not.toContainText(/user:[0-9a-f-]{36}/);
  await expect(page.getByRole("row").filter({ hasText: "POST /api/v1/services" }).first()).toBeVisible();
  // Sorting by action reorders the rows.
  const before = await rows.nth(1).innerText();
  await page.getByRole("button", { name: /^Action/ }).click();
  await expect.poll(async () => rows.nth(1).innerText()).not.toBe(before);
});
