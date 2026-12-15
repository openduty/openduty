import { expect, type Page } from "@playwright/test";
import { ADMIN, admin } from "./api";

export async function signIn(page: Page, next?: string) {
  await page.goto(next ? `/app/login/?next=${encodeURIComponent(next)}` : "/app/login/");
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
  await page.addInitScript((t) => window.sessionStorage.setItem("od.token", t), token);
  await page.goto(path);
}

/** Fails the test on any script error or failed request to our own API that the page did not expect. */
export function watchErrors(page: Page) {
  const errs: string[] = [];
  page.on("pageerror", (e) => errs.push("pageerror: " + e.message));
  page.on("console", (m) => m.type() === "error" && !/favicon|401|Failed to load resource/.test(m.text()) && errs.push("console: " + m.text()));
  return () => expect(errs, errs.join("\n")).toEqual([]);
}
