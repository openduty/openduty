import { expect, type Page } from "@playwright/test";
import { ADMIN, admin } from "./api";

export async function signIn(page: Page, next?: string) {
  await page.goto(next ? `/app/login/?next=${encodeURIComponent(next)}` : "/app/login/");
  // The email field takes focus when the page has started up. Typing before that loses the email: the page
  // resets the field when it takes over (seen on WebKit in CI as an empty email next to a filled password).
  await expect(page.getByLabel("Email")).toBeFocused();
  await page.getByLabel("Email").fill(ADMIN.email);
  await page.getByLabel("Password").fill(ADMIN.password);
  await page.getByRole("button", { name: "Sign in" }).click();
}

/**
 * Opens a page already signed in. Only the sign-in specs drive the form: everywhere else the session comes from the
 * API, so a click that lands before the page has hydrated cannot make an unrelated test fail.
 */
export async function signedIn(page: Page, path = "/app/incidents/") {
  const token = await admin();
  await page.context().addCookies([{ name: "od_web", value: token, url: new URL("/api/v1/", process.env.E2E_BASE ?? `http://127.0.0.1:${process.env.E2E_PORT ?? "18900"}`).href, httpOnly: true, sameSite: "Lax" }]);
  await page.goto(path);
}

/** Fails the test on any script error or failed request to our own API that the page did not expect. */
export function watchErrors(page: Page) {
  const errs: string[] = [];
  page.on("pageerror", (e) => errs.push("pageerror: " + e.message));
  page.on("console", (m) => m.type() === "error" && !/favicon|401|Failed to load resource/.test(m.text()) && errs.push("console: " + m.text()));
  return () => expect(errs, errs.join("\n")).toEqual([]);
}

export type Role = "viewer" | "responder" | "admin" | `target-${string}` | `twofa-${string}` | `tg-${string}`;

/** Opens a page signed in as the seeded member with that role (see serve.sh). */
export async function signedInAs(page: Page, role: Role, path: string) {
  const r = await fetch(`${process.env.E2E_BASE ?? `http://127.0.0.1:${process.env.E2E_PORT ?? "18900"}`}/api/v1/auth/login`, {
    method: "POST",
    headers: { "content-type": "application/json" },
    body: JSON.stringify({ email: `${role}-member@e2e.test`, password: ADMIN.password }),
  });
  if (!r.ok) throw new Error(`login as ${role}: ${r.status} ${await r.text()}`);
  const { token } = (await r.json()) as { token: string };
  await page.context().addCookies([{ name: "od_web", value: token, url: new URL("/api/v1/", process.env.E2E_BASE ?? `http://127.0.0.1:${process.env.E2E_PORT ?? "18900"}`).href, httpOnly: true, sameSite: "Lax" }]);
  await page.goto(path);
}
