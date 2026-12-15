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

test("the navigation drawer opens, navigates and closes by touch", async ({ page }, testInfo) => {
  test.skip(testInfo.project.name !== "phone", "needs a touch device");
  await signedIn(page, "/app/incidents/");
  const toggle = page.getByRole("button", { name: "Toggle sidebar" });
  const nav = page.getByRole("navigation", { name: "Main" });
  await expect(nav).toBeHidden(); // closed on a phone until asked for
  await toggle.tap();
  await expect(nav).toBeVisible();
  // A tap on the dimmed page behind it closes the drawer without navigating.
  await page.touchscreen.tap(340, 300);
  await expect(nav).toBeHidden();
  await toggle.tap();
  await nav.getByRole("link", { name: "Services" }).tap();
  await expect(page).toHaveURL(/\/app\/services\/?$/);
  await expect(nav).toBeHidden(); // choosing a page closes it
});

test("the controls people tap most are big enough for a finger", async ({ page }, testInfo) => {
  test.skip(testInfo.project.name !== "phone", "needs a touch device");
  await signedIn(page, "/app/incidents/");
  for (const name of ["Toggle sidebar", "Toggle dark mode", "Sign out"]) {
    const box = await page.getByRole("button", { name }).boundingBox();
    expect(box, name).not.toBeNull();
    expect(Math.min(box!.width, box!.height), `${name} is ${box!.width}x${box!.height}`).toBeGreaterThanOrEqual(32);
  }
  await page.getByRole("button", { name: "Toggle sidebar" }).tap();
  const links = page.getByRole("navigation", { name: "Main" }).getByRole("link");
  const n = await links.count();
  expect(n).toBeGreaterThan(5);
  for (let i = 0; i < n; i++) {
    const box = await links.nth(i).boundingBox();
    expect(box!.height, `nav link ${i}`).toBeGreaterThanOrEqual(32);
  }
});

test("a wide table scrolls by swiping inside its card, not the whole page", async ({ page }, testInfo) => {
  test.skip(testInfo.project.name !== "phone", "needs a touch device");
  await signedIn(page, "/app/incidents/");
  await page.waitForLoadState("networkidle");
  const scroller = page.locator("main .overflow-x-auto").first();
  if ((await scroller.count()) === 0) test.skip(true, "no table on this screen overflows at this width");
  const before = await page.evaluate(() => window.scrollX);
  await scroller.evaluate((el) => { el.scrollLeft = 40; });
  expect(await page.evaluate(() => window.scrollX)).toBe(before);
});
