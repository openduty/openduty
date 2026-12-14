import { test, expect } from "@playwright/test";
import AxeBuilder from "@axe-core/playwright";
import { alert, call, service, uniq } from "./api";
import { signedIn, watchErrors } from "./helpers";

// Registration is an installation-wide switch, so these steps share state and run in order, in one browser only
// (see testIgnore in playwright.config.ts). The switch is left closed at the end.
test.describe.configure({ mode: "serial" });

test.afterAll(async () => { await call("PUT", "/instance/settings", { registration_open: false }); });

test("closed by default: no link on the sign-in screen, and the register page says so", async ({ page }) => {
  await call("PUT", "/instance/settings", { registration_open: false });
  await page.goto("/app/login/");
  await expect(page.getByLabel("Email")).toBeVisible();
  await expect(page.getByRole("link", { name: "Create an account" })).toHaveCount(0);
  await page.goto("/app/register/");
  await expect(page.getByRole("status")).toContainText("turned off");
  await expect(page.getByLabel("Password")).toHaveCount(0);
});

test("an administrator turns registration on in settings", async ({ page }) => {
  const done = watchErrors(page);
  await signedIn(page, "/app/settings/");
  const box = page.getByRole("checkbox", { name: /anyone can register/i });
  await expect(box).not.toBeChecked();
  await box.click(); // the state changes once the server has confirmed it, so click and then wait
  await expect(box).toBeChecked();
  await expect(page.getByText("Set here.")).toBeVisible();
  done();
});

test("a visitor registers, gets an organization of their own, and sees nothing of anyone else's", async ({ page }) => {
  const mine = uniq("secret incident");
  await alert(await service(), mine);
  await page.goto("/app/login/");
  await page.getByRole("link", { name: "Create an account" }).click();
  await expect(page).toHaveURL(/\/app\/register\/$/);
  const a11y = await new AxeBuilder({ page }).withTags(["wcag2a", "wcag2aa", "wcag21aa"]).analyze();
  expect(a11y.violations.map((v) => `${v.id}: ${v.nodes.map((n) => n.target).join(" | ")}`)).toEqual([]);

  const email = `${uniq("visitor")}@e2e.test`;
  await page.getByLabel("Your name").fill("Visitor");
  await page.getByLabel("Email").fill(email);
  await page.getByLabel("Password").fill("a-long-password-1");
  await page.getByLabel("Organization").fill("Visitors Inc");
  await page.getByRole("button", { name: "Create account" }).click();

  await expect(page).toHaveURL(/\/app\/incidents\//);
  await expect(page.getByRole("navigation", { name: "Main" })).toBeVisible();
  await expect(page.getByText("All quiet")).toBeVisible();
  await expect(page.getByText(mine)).toHaveCount(0);
  // Not an administrator of the installation: the switch is not offered.
  await page.goto("/app/settings/");
  await expect(page.getByRole("heading", { name: "My settings" })).toBeVisible();
  await expect(page.getByRole("checkbox", { name: /anyone can register/i })).toHaveCount(0);
});

test("a taken email is refused with a clear message", async ({ page }) => {
  await page.goto("/app/register/");
  await page.getByLabel("Your name").fill("Admin Again");
  await page.getByLabel("Email").fill("admin@e2e.test");
  await page.getByLabel("Password").fill("a-long-password-1");
  await page.getByRole("button", { name: "Create account" }).click();
  await expect(page.getByRole("alert").filter({ hasText: /already exists/i })).toBeVisible();
  await expect(page).toHaveURL(/register/);
});

test("the administrator turns it off again and the page closes", async ({ page }) => {
  await signedIn(page, "/app/settings/");
  const box = page.getByRole("checkbox", { name: /anyone can register/i });
  await expect(box).toBeChecked();
  await box.click();
  await expect(box).not.toBeChecked();
  await page.context().clearCookies();
  await page.evaluate(() => sessionStorage.clear());
  await page.goto("/app/register/");
  await expect(page.getByRole("status")).toContainText("turned off");
});
