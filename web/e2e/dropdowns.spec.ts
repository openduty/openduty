import { test, expect } from "@playwright/test";
import { service } from "./api";
import { signedIn } from "./helpers";

// The table's page-size control is a plain dropdown on every list page.
test("a dropdown shows our chevron, not the browser's, and still works from the keyboard", async ({ page }) => {
  await service(); // the page-size dropdown only shows when the list has rows
  await signedIn(page, "/app/services/");
  const sel = page.locator("select").first();
  await expect(sel).toBeVisible();
  const st = await sel.evaluate((el) => { const c = getComputedStyle(el); return { app: c.appearance, bg: c.backgroundImage, pr: parseFloat(c.paddingRight) }; });
  expect(st.app).toBe("none");
  expect(st.bg).toContain("svg");
  expect(st.pr).toBeGreaterThanOrEqual(28);
  const values = await sel.locator("option").evaluateAll((o) => o.map((x) => (x as HTMLOptionElement).value));
  expect(values.length).toBeGreaterThan(1);
  await sel.focus();
  await sel.selectOption(values[1]);
  await expect(sel).toHaveValue(values[1]);
});

test("dropdowns are readable in the dark theme", async ({ page }) => {
  await service();
  await signedIn(page, "/app/services/");
  await page.evaluate(() => document.documentElement.classList.add("dark"));
  const bg = await page.locator("select").first().evaluate((el) => getComputedStyle(el).backgroundImage);
  expect(bg).toContain("a1a1aa");
});
