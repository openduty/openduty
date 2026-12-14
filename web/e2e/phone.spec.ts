import { test, expect } from "@playwright/test";
import { alert, service, uniq } from "./api";
import { signedIn } from "./helpers";

test("no page scrolls sideways at phone width", async ({ page }) => {
  const id = await alert(await service(), uniq("phone"));
  for (const p of ["/app/incidents/", `/app/incidents/detail/?id=${id}`, "/app/services/", "/app/oncall/", "/app/settings/"]) {
    await signedIn(page, p);
    await page.waitForLoadState("networkidle");
    const over = await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth);
    expect(over, `${p} overflows by ${over}px`).toBeLessThanOrEqual(1);
  }
});

test("an incident can be acknowledged from a phone", async ({ page }) => {
  const id = await alert(await service(), uniq("phone ack"));
  await signedIn(page, `/app/incidents/detail/?id=${id}`);
  const b = page.getByRole("button", { name: "Acknowledge" });
  await expect(b).toBeVisible();
  const box = await b.boundingBox();
  expect(box!.height).toBeGreaterThanOrEqual(32);
  await b.click();
  await expect(b).toHaveCount(0);
});
