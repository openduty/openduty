import { test, expect } from "@playwright/test";
import AxeBuilder from "@axe-core/playwright";
import { alert, service, uniq } from "./api";
import { signedIn } from "./helpers";

const pages = ["/app/incidents/", "/app/services/", "/app/oncall/", "/app/checks/", "/app/heartbeats/", "/app/agents/", "/app/maintenance/", "/app/status-pages/", "/app/team/", "/app/settings/", "/app/reports/"];

for (const dark of [false, true]) {
  test.describe(dark ? "dark" : "light", () => {
    test.beforeEach(async ({ page }) => {
      // The app is dark unless the stored choice says light (see the theme script in layout.tsx).
      await page.addInitScript((d) => localStorage.setItem("od.theme", d ? "dark" : "light"), dark);
    });
    test("sign-in screen has no accessibility violations", async ({ page }) => {
      await page.goto("/app/login/");
      await page.getByLabel("Email").waitFor();
      const r = await new AxeBuilder({ page }).withTags(["wcag2a", "wcag2aa", "wcag21aa"]).analyze();
      expect(r.violations.map((v) => `${v.id}: ${v.nodes.map((n) => n.target).join(" | ")}`)).toEqual([]);
    });
    for (const path of pages) {
      test(`${path} has no accessibility violations`, async ({ page }) => {
        await signedIn(page, path);
        await page.locator("main, h1").first().waitFor();
        await page.waitForLoadState("networkidle");
        const r = await new AxeBuilder({ page }).withTags(["wcag2a", "wcag2aa", "wcag21aa"]).analyze();
        expect(r.violations.map((v) => `${v.id}: ${v.nodes.map((n) => n.target).join(" | ")}`)).toEqual([]);
      });
    }
    test("incident detail has no accessibility violations", async ({ page }) => {
      const id = await alert(await service(), uniq("a11y"));
      await signedIn(page, `/app/incidents/detail/?id=${id}`);
      await page.getByRole("button", { name: "Acknowledge" }).waitFor();
      const r = await new AxeBuilder({ page }).withTags(["wcag2a", "wcag2aa", "wcag21aa"]).analyze();
      expect(r.violations.map((v) => `${v.id}: ${v.nodes.map((n) => n.target).join(" | ")}`)).toEqual([]);
    });
  });
}
