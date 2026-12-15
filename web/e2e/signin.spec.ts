import { test, expect, type Page } from "@playwright/test";
import AxeBuilder from "@axe-core/playwright";
import { ADMIN } from "./api";

// Sign-in screen polish (issue #118): small screens, zoom, keyboard-only, what a screen reader is told, the SSO return
// notices, motion and contrast with a notice showing. Plain sign-in, deep links and the axe pass of the bare screen are
// in auth.spec.ts and a11y.spec.ts.

const errorAlert = (page: Page) => page.locator('[role="alert"]:not(#__next-route-announcer__)');
const axe = (page: Page) => new AxeBuilder({ page }).withTags(["wcag2a", "wcag2aa", "wcag21aa"]).analyze();
const found = (r: Awaited<ReturnType<typeof axe>>) => r.violations.map((v) => `${v.id}: ${v.nodes.map((n) => n.target).join(" | ")}`);

const notices: Record<string, string> = {
  denied: "There is no account for that sign-in. Ask an administrator to add you.",
  no_access: "Your account does not belong to any organization yet.",
  domain: "Accounts from that email domain are not allowed here.",
  expired: "That sign-in took too long or was started in another browser. Please try again.",
  provider: "The identity provider declined the sign-in.",
  failed: "The identity provider's answer could not be verified.",
  not_configured: "Single sign-on is not set up.",
};

test.describe("small screens and zoom", () => {
  // 320 css px wide is what 200% zoom leaves on a 640 px window, the width WCAG 1.4.10 asks content to reflow to.
  for (const [name, size] of [["a phone", { width: 360, height: 740 }], ["320 px (200% zoom)", { width: 320, height: 568 }]] as const) {
    test(`on ${name} the form fits, nothing scrolls sideways and the button can be reached`, async ({ page }) => {
      await page.setViewportSize(size);
      await page.goto("/app/login/?sso_error=denied");
      await expect(page.getByLabel("Email")).toBeVisible();
      const m = await page.evaluate(() => ({ doc: document.documentElement.scrollWidth, win: window.innerWidth }));
      expect(m.doc).toBeLessThanOrEqual(m.win);
      for (const el of [page.getByLabel("Email"), page.getByLabel("Password"), page.getByRole("button", { name: "Sign in" }), errorAlert(page)]) {
        const box = await el.boundingBox();
        expect(box, "element has a box").not.toBeNull();
        expect(box!.x).toBeGreaterThanOrEqual(0);
        expect(box!.x + box!.width).toBeLessThanOrEqual(size.width);
      }
      const button = await page.getByRole("button", { name: "Sign in" }).boundingBox();
      expect(button!.height).toBeGreaterThanOrEqual(24); // WCAG 2.2 target size minimum
      expect(found(await axe(page))).toEqual([]);
    });
  }
});

test.describe("keyboard only", () => {
  test("the email field has focus on arrival, Tab walks the form in order, and Enter signs in", async ({ page, browserName }) => {
    await page.goto("/app/login/");
    const email = page.getByLabel("Email");
    await expect(email).toBeFocused();
    await page.keyboard.type(ADMIN.email);
    await page.keyboard.press("Tab");
    await expect(page.getByLabel("Password")).toBeFocused();
    await page.keyboard.type(ADMIN.password);
    // Safari leaves buttons out of the Tab order unless a system setting is on, so there the form is sent with Enter
    // from the password field, which is what its users do. Everywhere else the button must be next in line.
    if (browserName !== "webkit") {
      await page.keyboard.press("Tab");
      await expect(page.getByRole("button", { name: "Sign in" })).toBeFocused();
    }
    await page.keyboard.press("Enter");
    await expect(page).toHaveURL(/\/app\/(incidents|$)/);
    await expect(page.getByRole("navigation", { name: "Main" })).toBeVisible();
  });

  test("every control that takes focus shows it", async ({ page }) => {
    await page.goto("/app/login/");
    await page.getByLabel("Email").waitFor();
    const seen: string[] = [];
    for (let i = 0; i < 6; i++) {
      const visible = await page.evaluate(() => {
        const el = document.activeElement as HTMLElement | null;
        if (!el || el === document.body) return null;
        const s = getComputedStyle(el);
        const outline = s.outlineStyle !== "none" && parseFloat(s.outlineWidth) > 0;
        const ring = s.boxShadow !== "none" && s.boxShadow !== "";
        return { tag: el.tagName + (el.id ? "#" + el.id : ""), shown: outline || ring };
      });
      if (visible) {
        seen.push(visible.tag);
        expect(visible.shown, `${visible.tag} shows no focus indicator`).toBe(true);
      }
      await page.keyboard.press("Tab");
    }
    expect(seen.length).toBeGreaterThanOrEqual(3); // email, password, the button
  });

  test("a refused sign-in keeps what was typed and leaves focus where the person can fix it", async ({ page }) => {
    await page.goto("/app/login/");
    await page.getByLabel("Email").fill(ADMIN.email);
    await page.getByLabel("Password").fill("not-the-password");
    await page.keyboard.press("Enter");
    await expect(errorAlert(page)).toBeVisible();
    await expect(page.getByLabel("Email")).toHaveValue(ADMIN.email);
    // Focus is not left on <body> or lost: a keyboard user can carry on from where they were.
    const active = await page.evaluate(() => document.activeElement?.tagName);
    expect(active).not.toBe("BODY");
  });
});

test.describe("what a screen reader is told", () => {
  test("a refusal is one alert holding a fixed text, and the page is not a dead end", async ({ page }) => {
    await page.goto("/app/login/");
    // Live regions announce what is inserted into them: the alert must not exist before the error does.
    await expect(errorAlert(page)).toHaveCount(0);
    await page.getByLabel("Email").fill(ADMIN.email);
    await page.getByLabel("Password").fill("not-the-password");
    await page.getByRole("button", { name: "Sign in" }).click();
    await expect(errorAlert(page)).toHaveCount(1);
    await expect(errorAlert(page)).not.toBeEmpty();
    await expect(page.getByRole("heading", { level: 1 })).toHaveCount(1);
    await expect(page).toHaveTitle(/\S/);
    // Every field is reachable by its label, which is how a screen reader names it.
    await expect(page.getByLabel("Email")).toHaveAttribute("type", "email");
    await expect(page.getByLabel("Password")).toHaveAttribute("type", "password");
    await expect(page.getByLabel("Email")).toHaveAttribute("autocomplete", "username");
    await expect(page.getByLabel("Password")).toHaveAttribute("autocomplete", "current-password");
  });

  test("the OPENDUTY wordmark is decoration and is not read out", async ({ page }) => {
    await page.goto("/app/login/");
    await expect(page.locator("p[aria-hidden='true']", { hasText: "OPENDUTY" })).toHaveCount(1);
  });
});

test.describe("the single sign-on return path", () => {
  for (const [key, text] of Object.entries(notices)) {
    test(`?sso_error=${key} shows its fixed text as an alert and the form stays usable`, async ({ page }) => {
      await page.goto(`/app/login/?sso_error=${key}`);
      await expect(errorAlert(page)).toHaveText(text);
      await expect(page.getByLabel("Email")).toBeVisible();
    });
  }

  test("an unknown or hostile sso_error shows nothing and echoes nothing", async ({ page }) => {
    await page.goto("/app/login/?sso_error=%3Cimg%20src%3Dx%20onerror%3Dalert(1)%3E");
    await expect(page.getByLabel("Email")).toBeVisible();
    await expect(errorAlert(page)).toHaveCount(0);
    await expect(page.locator("img[src='x']")).toHaveCount(0);
    expect(await page.content()).not.toContain("onerror=alert");
  });

  test("coming back with no matching sign-in ends on the form with the 'took too long' notice, not on a spinner", async ({ page }) => {
    await page.goto("/app/login/?sso=1");
    await expect(errorAlert(page)).toHaveText(notices.expired);
    await expect(page.getByText("Signing you in…")).toHaveCount(0);
    await expect(page.getByLabel("Email")).toBeVisible();
  });

  test("the notice goes away once the person starts signing in", async ({ page }) => {
    await page.goto("/app/login/?sso_error=denied");
    await expect(errorAlert(page)).toHaveText(notices.denied);
    await page.getByLabel("Email").fill(ADMIN.email);
    await page.getByLabel("Password").fill("not-the-password");
    await page.getByRole("button", { name: "Sign in" }).click();
    await expect(errorAlert(page)).toHaveCount(1);
    await expect(errorAlert(page)).not.toHaveText(notices.denied);
  });
});

for (const dark of [false, true]) {
  test.describe(dark ? "dark" : "light", () => {
    test.beforeEach(async ({ page }) => {
      await page.addInitScript((d) => localStorage.setItem("od.theme", d ? "dark" : "light"), dark);
    });

    test("every notice and the refusal message meet contrast and have no other violations", async ({ page }) => {
      for (const key of Object.keys(notices)) {
        await page.goto(`/app/login/?sso_error=${key}`);
        await expect(errorAlert(page)).toBeVisible();
        expect(found(await axe(page)), `notice ${key}`).toEqual([]);
      }
      await page.goto("/app/login/");
      await page.getByLabel("Email").fill(ADMIN.email);
      await page.getByLabel("Password").fill("not-the-password");
      await page.getByRole("button", { name: "Sign in" }).click();
      await expect(errorAlert(page)).toBeVisible();
      expect(found(await axe(page))).toEqual([]);
    });

    test("with a field focused the focus ring is visible against the card", async ({ page }) => {
      await page.goto("/app/login/");
      await expect(page.getByLabel("Email")).toBeFocused();
      const s = await page.getByLabel("Email").evaluate((el) => {
        const c = getComputedStyle(el);
        return { outline: c.outlineStyle !== "none" && parseFloat(c.outlineWidth) > 0, shadow: c.boxShadow !== "none" };
      });
      expect(s.outline || s.shadow).toBe(true);
    });
  });
}

test("with reduced motion requested, nothing on the sign-in screen animates", async ({ page }) => {
  await page.emulateMedia({ reducedMotion: "reduce" });
  await page.goto("/app/login/?sso_error=denied");
  await expect(errorAlert(page)).toBeVisible();
  const running = await page.evaluate(() =>
    document.getAnimations().filter((a) => a.playState === "running" && (a.effect?.getComputedTiming().iterations ?? 1) === Infinity).length);
  expect(running).toBe(0);
  // The button's own spinner is the one allowed motion, and only while busy: at rest there is none.
  await expect(page.locator(".animate-spin")).toHaveCount(0);
});

// The single sign-on button. The harness has no identity provider, so the only thing made up here is the sign-in screen's
// configuration (the answer of /auth/config, so that the button is drawn); everything else is the real server. Following the
// button therefore reaches the real "start" address of a server with no provider and comes back with the real
// not_configured notice. The round trip through a provider is covered by the Go tests of internal/oidcauth, not here.
test.describe("the single sign-on button", () => {
  test.beforeEach(async ({ page }) => {
    await page.route("**/api/v1/auth/config", async (route) => {
      const real = await (await route.fetch()).json();
      await route.fulfill({ json: { ...real, sso: { enabled: true, label: "Continue with Example ID", start_url: "/api/v1/auth/oidc/start" } } });
    });
  });
  const button = (page: Page) => page.getByRole("link", { name: "Continue with Example ID" });

  test("is a link that follows the password form in the Tab order and carries the same-site next address", async ({ page, browserName }) => {
    await page.goto("/app/login/?next=%2Fapp%2Fservices%2F");
    await expect(button(page)).toBeVisible();
    await expect(button(page)).toHaveAttribute("href", /^\/api\/v1\/auth\/oidc\/start\?next=/);
    // Safari leaves links out of the Tab order unless a system setting is on, so the keyboard walk is not asserted there.
    if (browserName === "webkit") return;
    await page.getByLabel("Email").focus();
    await page.keyboard.press("Tab"); // password
    // The sign-in button may or may not come first (it is a button), so walk until the link.
    for (let i = 0; i < 4 && !(await button(page).evaluate((el) => el === document.activeElement)); i++) await page.keyboard.press("Tab");
    await expect(button(page)).toBeFocused();
  });

  test("a hostile next address is not passed on to the provider", async ({ page }) => {
    await page.goto("/app/login/?next=https%3A%2F%2Fevil.example%2Fsteal");
    const href = (await button(page).getAttribute("href")) ?? "";
    expect(href).not.toContain("evil.example");
  });

  for (const dark of [false, true]) {
    test(`fits 320 px, shows a focus ring and passes the accessibility checks (${dark ? "dark" : "light"})`, async ({ page }) => {
      await page.addInitScript((d) => localStorage.setItem("od.theme", d ? "dark" : "light"), dark);
      await page.setViewportSize({ width: 320, height: 568 });
      await page.goto("/app/login/");
      await expect(button(page)).toBeVisible();
      const m = await page.evaluate(() => ({ doc: document.documentElement.scrollWidth, win: window.innerWidth }));
      expect(m.doc).toBeLessThanOrEqual(m.win);
      const box = await button(page).boundingBox();
      expect(box!.x + box!.width).toBeLessThanOrEqual(320);
      expect(box!.height).toBeGreaterThanOrEqual(24);
      await button(page).focus();
      const ring = await button(page).evaluate((el) => { const c = getComputedStyle(el); return (c.outlineStyle !== "none" && parseFloat(c.outlineWidth) > 0) || c.boxShadow !== "none"; });
      expect(ring, "no focus indicator on the sign-in link").toBe(true);
      expect(found(await axe(page))).toEqual([]);
    });
  }

  test("following it on a server with no provider comes back to the form with the real notice", async ({ page }) => {
    await page.goto("/app/login/");
    await button(page).click();
    await expect(page).toHaveURL(/\/app\/login\/\?.*sso_error=not_configured/);
    await expect(errorAlert(page)).toHaveText(notices.not_configured);
  });
});
