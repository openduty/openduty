import { test, expect } from "@playwright/test";
import { uniq } from "./api";
import { signedIn, watchErrors } from "./helpers";

function local(d: Date) {
  const p = (n: number) => String(n).padStart(2, "0");
  return `${d.getFullYear()}-${p(d.getMonth() + 1)}-${p(d.getDate())}T${p(d.getHours())}:${p(d.getMinutes())}`;
}

test("create a schedule, add a rotation, add an override, then remove it", async ({ page }) => {
  const done = watchErrors(page);
  const name = uniq("sched");
  await signedIn(page, "/app/oncall/");

  await page.getByRole("button", { name: "New schedule" }).click();
  await page.getByLabel("Name").fill(name);
  await page.getByRole("button", { name: "Create" }).click();
  const card = page.getByRole("listitem").filter({ hasText: name });
  await expect(card).toBeVisible();
  await expect(card.getByText("No shifts are scheduled.")).toBeVisible();

  await card.getByRole("button", { name: "Add rotation" }).click();
  const add = page.getByRole("button", { name: "Add", exact: true });
  await expect(add).toBeDisabled(); // nobody chosen yet
  await page.getByRole("checkbox").first().check();
  await expect(add).toBeEnabled();
  await add.click();
  await expect(page.getByText("Rotation added")).toBeVisible();
  await expect(card.getByText("No shifts are scheduled.")).toHaveCount(0);
  await expect(card.getByText("Next 14 days")).toBeVisible();

  const from = new Date(Date.now() + 2 * 86400_000);
  from.setHours(10, 0, 0, 0);
  const until = new Date(from.getTime() + 2 * 3600_000);
  await card.getByRole("button", { name: "Add override" }).click();
  await page.getByLabel("From").fill(local(from));
  await page.getByLabel("Until").fill(local(until));
  await page.getByRole("button", { name: "Add override" }).last().click();
  await expect(card.getByText("Override", { exact: true }).first()).toBeVisible();

  page.once("dialog", (d) => void d.accept());
  await card.getByRole("button", { name: /Remove the override for/ }).click();
  await expect(page.getByText("Override removed")).toBeVisible();
  await expect(card.getByText("Override", { exact: true })).toHaveCount(0);
  done();
});

test("an override that ends before it starts is refused and says why", async ({ page }) => {
  const name = uniq("sched");
  await signedIn(page, "/app/oncall/");
  await page.getByRole("button", { name: "New schedule" }).click();
  await page.getByLabel("Name").fill(name);
  await page.getByRole("button", { name: "Create" }).click();
  const card = page.getByRole("listitem").filter({ hasText: name });
  await card.getByRole("button", { name: "Add override" }).click();
  const t = new Date(Date.now() + 86400_000);
  await page.getByLabel("From").fill(local(t));
  await page.getByLabel("Until").fill(local(new Date(t.getTime() - 3600_000)));
  await page.getByRole("button", { name: "Add override" }).last().click();
  await expect(page.locator('[role="alert"]:not(#__next-route-announcer__)')).toBeVisible();
  await page.getByRole("button", { name: "Cancel" }).click();
  await expect(card.getByText("Override", { exact: true })).toHaveCount(0);
});

test("weekday hours can be changed to overnight coverage and cleared", async ({ page }) => {
  const name = uniq("hours");
  await signedIn(page, "/app/oncall/");
  await page.getByRole("button", { name: "New schedule" }).click();
  await page.getByLabel("Name").fill(name);
  await page.getByRole("button", { name: "Create" }).click();
  const card = page.getByRole("listitem").filter({ hasText: name });
  await card.getByRole("button", { name: "Add rotation" }).click();
  await page.getByRole("checkbox").first().check();
  await page.getByRole("button", { name: "Add window" }).click();
  await page.getByLabel("Rotation time zone").fill("Europe/Rome");
  await page.getByRole("button", { name: "Add", exact: true }).click();
  await expect(card.getByText(/^Uncovered/).first()).toBeVisible();
  const edit = card.getByRole("button", { name: /Edit hours/ });
  await edit.click();
  await expect(page.getByLabel("Rotation time zone")).toHaveValue("Europe/Rome");
  await page.getByLabel("Starts", { exact: true }).fill("22:00");
  await page.getByLabel("Ends", { exact: true }).fill("06:00");
  await expect(page.getByText("Ends the following day.")).toBeVisible();
  await page.getByRole("button", { name: "Save hours" }).click();
  await expect(page.getByText("Rotation hours saved")).toBeVisible();
  await page.reload();
  await edit.click();
  await expect(page.getByLabel("Ends", { exact: true })).toHaveValue("06:00");
  await page.getByRole("button", { name: "Remove window" }).click();
  await page.getByRole("button", { name: "Save hours" }).click();
  await expect(page.getByText("Rotation hours saved")).toBeVisible();
  await expect(card.getByText(/^Uncovered/)).toHaveCount(0);
});
