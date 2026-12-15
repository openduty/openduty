import { test, expect } from "@playwright/test";
import AxeBuilder from "@axe-core/playwright";
import { alert, call, service, uniq } from "./api";
import { signedIn, watchErrors } from "./helpers";

// Registration is an installation-wide switch, so these steps share state and run in order, in one browser only
// (see testIgnore in playwright.config.ts). The switch is left closed at the end.
test.describe.configure({ mode: "serial" });

test.afterAll(async () => {
  await call("PUT", "/instance/settings", { registration_open: false, registration_verify_email: false, blocked_domains: [], default_quotas: { services: null, checks: null, members: null } });
});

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
  await page.context().clearCookies();
  await page.evaluate(() => sessionStorage.clear());
  await page.goto("/app/register/");
  await expect(page.getByRole("status")).toContainText("turned off");
});

// ---- email confirmation (issue #122) ----
// The link in the message carries a signature only the server can make, so the happy path (open the link, press the
// button, sign in) is covered by the API tests. These cover what a person sees on the way.

test("with confirmation on, registering asks to check email and signs nobody in", async ({ page }) => {
  await call("PUT", "/instance/settings", { registration_open: true, registration_verify_email: true });
  const email = `${uniq("pending")}@e2e.test`;
  await page.goto("/app/register/");
  await page.getByLabel("Your name").fill("Pending Person");
  await page.getByLabel("Email").fill(email);
  await page.getByLabel("Password").fill("a-long-password-1");
  await page.getByRole("button", { name: "Create account" }).click();

  const note = page.getByRole("status");
  await expect(note).toContainText("Check your email");
  await expect(note).toContainText(email);
  await expect(page).toHaveURL(/\/app\/register\/$/);
  expect(await page.evaluate(() => sessionStorage.length)).toBe(0); // nothing was signed in
  const a11y = await new AxeBuilder({ page }).withTags(["wcag2a", "wcag2aa", "wcag21aa"]).analyze();
  expect(a11y.violations.map((v) => `${v.id}: ${v.nodes.map((n) => n.target).join(" | ")}`)).toEqual([]);

  // Signing in is refused with the reason, and the person can ask for the link again.
  await page.goto("/app/login/");
  await page.getByLabel("Email").fill(email);
  await page.getByLabel("Password").fill("a-long-password-1");
  await page.getByRole("button", { name: "Sign in" }).click();
  await expect(page.getByRole("alert").filter({ hasText: /confirm your email address/i })).toBeVisible();
  await expect(page).toHaveURL(/login/);
  await page.getByRole("button", { name: "Send the confirmation link again" }).click();
  await expect(page.getByText(/we sent the link again/i)).toBeVisible();
});

test("the confirmation page shows a button first, and says plainly when a link is bad", async ({ page }) => {
  await page.goto("/app/verify/");
  await expect(page.getByRole("alert").filter({ hasText: "incomplete" })).toBeVisible();
  await expect(page.getByRole("button", { name: /confirm my email/i })).toHaveCount(0);

  await page.goto("/app/verify/?token=not-a-real-link");
  const button = page.getByRole("button", { name: "Confirm my email address" });
  await expect(button).toBeVisible(); // opening the link confirms nothing by itself
  const a11y = await new AxeBuilder({ page }).withTags(["wcag2a", "wcag2aa", "wcag21aa"]).analyze();
  expect(a11y.violations.map((v) => `${v.id}: ${v.nodes.map((n) => n.target).join(" | ")}`)).toEqual([]);
  await button.click();
  await expect(page.getByRole("alert").filter({ hasText: /not valid/i })).toBeVisible();
});

test("an administrator sees the confirmation, blocklist, limits and administrators settings", async ({ page }) => {
  const done = watchErrors(page);
  await signedIn(page, "/app/settings/");
  await expect(page.getByRole("checkbox", { name: /must confirm their email/i })).toBeChecked();

  // A blocked domain is saved, and then refuses a sign-up from it.
  await page.getByLabel("Blocked email domains").fill("blocked-e2e.test");
  await page.getByRole("button", { name: "Save domains" }).click();
  await expect(page.getByText("Blocked domains saved")).toBeVisible();
  // Limits for new organizations are saved as numbers.
  await page.getByLabel("Services").fill("3");
  await page.getByRole("button", { name: "Save limits" }).click();
  await expect(page.getByText("Default limits saved")).toBeVisible();
  await expect(page.getByLabel("Services")).toHaveValue("3");

  // The only administrator cannot be removed.
  const admins = page.getByRole("heading", { name: "Administrators" }).locator("xpath=ancestor::*[contains(@class,'rounded') or self::section][1]");
  await expect(admins.getByText("admin@e2e.test")).toBeVisible();
  await expect(admins.getByRole("button", { name: "Remove" })).toBeDisabled();
  done();

  await page.context().clearCookies();
  await page.context().clearCookies();
  await page.evaluate(() => sessionStorage.clear());
  await page.goto("/app/register/");
  await page.getByLabel("Your name").fill("Blocked Person");
  await page.getByLabel("Email").fill(`${uniq("b")}@blocked-e2e.test`);
  await page.getByLabel("Password").fill("a-long-password-1");
  await page.getByRole("button", { name: "Create account" }).click();
  await expect(page.getByRole("alert").filter({ hasText: /email domain cannot be used/i })).toBeVisible();
});
