import { test, expect } from "@playwright/test";
import { alert, service, uniq } from "./api";
import { signedIn } from "./helpers";

// 400% zoom on a 1280px screen is a 320px-wide page (WCAG 1.4.10 reflow): nothing may need sideways scrolling and
// nothing may be clipped off the left edge.
test.use({ viewport: { width: 320, height: 640 } });

test("every main page reflows at 400% zoom", async ({ page }) => {
  const id = await alert(await service(), uniq("zoom"));
  const pages = ["/app/incidents/", `/app/incidents/detail/?id=${id}`, "/app/services/", "/app/oncall/", "/app/checks/", "/app/heartbeats/", "/app/agents/", "/app/maintenance/", "/app/status-pages/", "/app/team/", "/app/settings/", "/app/reports/", "/app/audit/"];
  for (const p of pages) {
    await signedIn(page, p);
    await page.waitForLoadState("networkidle");
    const over = await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth);
    expect(over, `${p} overflows by ${over}px`).toBeLessThanOrEqual(1);
  }
});

test("the sign-in form fits at 400% zoom", async ({ page }) => {
  await page.goto("/app/login/");
  for (const name of ["Email", "Password"]) {
    const box = await page.getByLabel(name).boundingBox();
    expect(box!.x).toBeGreaterThanOrEqual(0);
    expect(box!.x + box!.width).toBeLessThanOrEqual(320);
  }
});
