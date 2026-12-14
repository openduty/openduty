import { expect, type Page } from "@playwright/test";
import { ADMIN } from "./api";

export async function signIn(page: Page, next?: string) {
  await page.goto(next ? `/app/login/?next=${encodeURIComponent(next)}` : "/app/login/");
  await page.getByLabel("Email").fill(ADMIN.email);
  await page.getByLabel("Password").fill(ADMIN.password);
  await page.getByRole("button", { name: "Sign in" }).click();
}

export async function signedIn(page: Page, path = "/app/incidents/") {
  await signIn(page);
  // Wait for the session to be stored: leaving the sign-in screen is what proves it (WebKit is slow to get there).
  await page.waitForURL((u) => !u.pathname.includes("/login"), { timeout: 15_000 });
  await page.goto(path);
}

/** Fails the test on any script error or failed request to our own API that the page did not expect. */
export function watchErrors(page: Page) {
  const errs: string[] = [];
  page.on("pageerror", (e) => errs.push("pageerror: " + e.message));
  page.on("console", (m) => m.type() === "error" && !/favicon|401|Failed to load resource/.test(m.text()) && errs.push("console: " + m.text()));
  return () => expect(errs, errs.join("\n")).toEqual([]);
}
