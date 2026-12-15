import { test, expect, type Page } from "@playwright/test";
import AxeBuilder from "@axe-core/playwright";
import { ADMIN, call } from "./api";
import { totp } from "./totp";

// The two-factor step of the sign-in screen (issue #118). Each browser project has its own seeded member (twofa-<project>,
// see serve.sh) so the projects can run in parallel, and each test resets that member's second factor and enrols a new
// one first, so the tests do not depend on each other or on the order they run in.

test.describe.configure({ mode: "serial" });

const errorAlert = (page: Page) => page.locator('[role="alert"]:not(#__next-route-announcer__)');
const axe = (page: Page) => new AxeBuilder({ page }).withTags(["wcag2a", "wcag2aa", "wcag21aa"]).analyze();
const found = (r: Awaited<ReturnType<typeof axe>>) => r.violations.map((v) => `${v.id}: ${v.nodes.map((n) => n.target).join(" | ")}`);

const base = () => `http://127.0.0.1:${process.env.E2E_PORT ?? "18900"}/api/v1`;
async function asMember(email: string) {
  const r = await fetch(base() + "/auth/login", { method: "POST", headers: { "content-type": "application/json" }, body: JSON.stringify({ email, password: ADMIN.password }) });
  if (!r.ok) throw new Error(`login ${email}: ${r.status} ${await r.text()}`);
  const { token } = (await r.json()) as { token: string };
  return (method: string, path: string, body?: unknown) =>
    fetch(base() + path, { method, headers: { "content-type": "application/json", authorization: `Bearer ${token}` }, body: body === undefined ? undefined : JSON.stringify(body) });
}

/** Turns two-factor on for this project's member from a clean state and returns what is needed to sign in with it. */
async function enrol(project: string) {
  const email = `twofa-${project}-member@e2e.test`;
  // A second factor left from an earlier run on a reused server is removed by an administrator, as a real one would be.
  const members = (await call("GET", "/members")).members as { id: string; email: string }[];
  const id = members.find((m) => m.email === email)?.id;
  if (!id) throw new Error(`${email} is not seeded`);
  await call("DELETE", `/members/${id}/two-factor`).catch(() => undefined); // nothing to remove is fine
  const me = await asMember(email);
  const setup = await me("POST", "/me/two-factor/setup");
  if (!setup.ok) throw new Error(`setup: ${setup.status} ${await setup.text()}`);
  const { secret } = (await setup.json()) as { secret: string };
  const enable = await me("POST", "/me/two-factor/enable", { code: totp(secret) });
  if (!enable.ok) throw new Error(`enable: ${enable.status} ${await enable.text()}`);
  const { recovery_codes } = (await enable.json()) as { recovery_codes: string[] };
  return { email, secret, recovery: recovery_codes };
}

/** Types the password and arrives at the code step. */
async function toCodeStep(page: Page, email: string) {
  await page.goto("/app/login/");
  await expect(page.getByLabel("Email")).toBeFocused();
  await page.getByLabel("Email").fill(email);
  await page.getByLabel("Password").fill(ADMIN.password);
  await page.getByRole("button", { name: "Sign in" }).click();
  await expect(page.getByLabel("Code")).toBeVisible();
}

test("a right password leads to the code step, which is announced, named and focused", async ({ page }, info) => {
  const m = await enrol(info.project.name);
  await toCodeStep(page, m.email);
  await expect(page.getByLabel("Code")).toBeFocused(); // a keyboard or screen-reader user lands where they must type
  await expect(page.getByLabel("Code")).toHaveAttribute("autocomplete", "one-time-code");
  await expect(page.getByText("The 6-digit code from your authenticator app, or one of your recovery codes.")).toBeVisible();
  await expect(page.getByLabel("Password")).toHaveCount(0); // the password form is gone, not just hidden behind
  await expect(page).toHaveURL(/login/);
  expect(found(await axe(page))).toEqual([]);
});

test("a wrong code is refused with an alert and the step stays, then the right code signs in from the keyboard alone", async ({ page }, info) => {
  const m = await enrol(info.project.name);
  await toCodeStep(page, m.email);
  await page.keyboard.type("000000");
  await page.keyboard.press("Enter");
  await expect(errorAlert(page)).toBeVisible();
  await expect(page.getByLabel("Code")).toBeVisible();
  await expect(page).toHaveURL(/login/);
  // The next step: the server accepts one either side of now, and has already seen the step used to turn it on.
  await page.getByLabel("Code").fill(totp(m.secret, 1));
  await page.keyboard.press("Enter");
  await expect(page).toHaveURL(/\/app\/(incidents|$)/);
  await expect(page.getByRole("navigation", { name: "Main" })).toBeVisible();
});

test("a recovery code signs in once and is refused the second time", async ({ page, context }, info) => {
  const m = await enrol(info.project.name);
  await toCodeStep(page, m.email);
  await page.getByLabel("Code").fill(m.recovery[0]);
  await page.getByRole("button", { name: "Verify" }).click();
  await expect(page).toHaveURL(/\/app\/(incidents|$)/);
  await context.clearCookies();
  await page.evaluate(() => sessionStorage.clear());
  await toCodeStep(page, m.email);
  await page.getByLabel("Code").fill(m.recovery[0]);
  await page.getByRole("button", { name: "Verify" }).click();
  await expect(errorAlert(page)).toBeVisible();
  await expect(page).toHaveURL(/login/);
});

test("Start again returns to the password form with the email field focused", async ({ page }, info) => {
  const m = await enrol(info.project.name);
  await toCodeStep(page, m.email);
  await page.getByRole("button", { name: "Start again" }).click();
  await expect(page.getByLabel("Email")).toBeVisible();
  await expect(page.getByLabel("Code")).toHaveCount(0);
  await expect(page.getByLabel("Email")).toBeFocused();
});

test("the code step fits a 320 px screen and shows no accessibility violations in either theme", async ({ page }, info) => {
  const m = await enrol(info.project.name);
  await page.setViewportSize({ width: 320, height: 568 });
  for (const dark of [false, true]) {
    await page.addInitScript((d) => localStorage.setItem("od.theme", d ? "dark" : "light"), dark);
    await toCodeStep(page, m.email);
    const w = await page.evaluate(() => ({ doc: document.documentElement.scrollWidth, win: window.innerWidth }));
    expect(w.doc).toBeLessThanOrEqual(w.win);
    for (const el of [page.getByLabel("Code"), page.getByRole("button", { name: "Verify" }), page.getByRole("button", { name: "Start again" })]) {
      const box = await el.boundingBox();
      expect(box!.x).toBeGreaterThanOrEqual(0);
      expect(box!.x + box!.width).toBeLessThanOrEqual(320);
    }
    expect(found(await axe(page)), dark ? "dark" : "light").toEqual([]);
  }
});
