import { test, expect } from "@playwright/test";
import { ADMIN, alert, service, uniq } from "./api";
import { signIn, signedIn, watchErrors } from "./helpers";

test.describe("signing in", () => {
  test("a wrong password is refused and says so", async ({ page }) => {
    await page.goto("/app/login/");
    await page.getByLabel("Email").fill(ADMIN.email);
    await page.getByLabel("Password").fill("not-the-password");
    await page.getByRole("button", { name: "Sign in" }).click();
    // Next.js keeps its own (usually empty) route announcer with role=alert; the error is the other one.
    await expect(page.locator('[role="alert"]:not(#__next-route-announcer__)')).toBeVisible();
    await expect(page).toHaveURL(/login/);
  });

  test("the right password lands in the app, and sign-out returns to the sign-in screen", async ({ page }) => {
    const done = watchErrors(page);
    await signIn(page);
    await expect(page).toHaveURL(/\/app\/(incidents|$)/);
    await expect(page.getByRole("navigation", { name: "Main" })).toBeVisible();
    await page.getByRole("button", { name: /sign out/i }).click();
    await expect(page).toHaveURL(/login/);
    done();
  });

  test("an incident link opened while signed out lands on that incident after sign-in", async ({ page }) => {
    const svc = await service();
    const title = uniq("deep link");
    const id = await alert(svc, title);
    await page.goto(`/app/incidents/detail/?id=${id}`);
    await expect(page).toHaveURL(/login/);
    await page.getByLabel("Email").fill(ADMIN.email);
    await page.getByLabel("Password").fill(ADMIN.password);
    await page.getByRole("button", { name: "Sign in" }).click();
    await expect(page).toHaveURL(new RegExp(`incidents/detail/\\?id=${id}`));
    await expect(page.getByRole("heading", { name: title })).toBeVisible();
  });

  test("a hostile next address is not followed", async ({ page }) => {
    await signIn(page, "https://evil.example/steal");
    // The login address itself carries the hostile value in its query, so wait until sign-in has moved on, then
    // check where it landed: still our own origin, never the one in next.
    await expect(page).toHaveURL((u) => !u.pathname.includes("/login"));
    expect(new URL(page.url()).hostname).toBe("127.0.0.1");
  });
});

test.describe("old addresses", () => {
  const id = "3f1c0a9e-1111-4222-8333-444455556666";
  for (const [from, to] of [
    ["/", "/app/"],
    ["/login", "/app/login/"],
    ["/agents", "/app/agents/"],
    [`/incidents/${id}`, `/app/incidents/detail/?id=${id}`],
  ] as const) {
    test(`${from} goes to the styled app`, async ({ page, baseURL }) => {
      const response = await page.goto(from);
      expect(response?.url()).toBe(new URL(to, baseURL).href);
    });
  }
});

test("a signed-in page never loads a remote resource", async ({ page }) => {
  const remote: string[] = [];
  page.on("request", (r) => { const u = new URL(r.url()); if (u.hostname !== "127.0.0.1") remote.push(r.url()); });
  await signedIn(page);
  await page.waitForLoadState("networkidle");
  expect(remote).toEqual([]);
});
