import { test, expect } from "@playwright/test";
import { ADMIN, alert, call, service, uniq } from "./api";
import { signedIn } from "./helpers";

test("push selects its organization before routing and bulk response", async ({ page }) => {
  const title = uniq("alert");
  const id = await alert(await service(), title);
  const { org_id } = await call("GET", "/me");
  await page.addInitScript(() => localStorage.setItem("od.org", "aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa"));
  const me = page.waitForRequest(r => r.url().endsWith("/api/v1/me"));
  await signedIn(page, `/app/incidents/detail/?id=${id}&org=${org_id}`);
  expect((await me).headers()["x-openduty-org"]).toBe(org_id);
  await page.getByRole("button", { name: "Escalate or reassign" }).click();
  expect(await page.evaluate(() => localStorage.getItem("od.org"))).toBe(org_id);
  expect(page.url()).not.toContain("&org=");
  await expect(page.getByLabel("Page now").locator('option[value^="policy/"]').first()).toBeAttached();
  const policy = await page.getByLabel("Page now").locator('option[value^="policy/"]').first().getAttribute("value");
  await page.getByLabel("Page now").selectOption(policy!);
  await page.getByRole("button", { name: "Confirm routing" }).click();
  await expect(page.getByText("Paging queued")).toBeVisible();
  await page.getByRole("link", { name: "Incidents", exact: true }).last().click();
  page.on("dialog", dialog => dialog.accept());
  for (const action of ["Acknowledge", "Resolve"]) {
    await page.getByRole("checkbox", { name: "Select " + title }).check();
    await page.getByRole("button", { name: action + " selected" }).click();
    await expect(page.getByText(title + " · " + (action === "Resolve" ? "resolved" : "acknowledged"))).toBeVisible();
  }
});

test("the selected organization survives closing all tabs", async ({ page, context }) => {
  await page.goto("/app/login/");
  await expect(page.getByLabel("Email")).toBeFocused();
  await page.getByLabel("Email").fill("switch@e2e.test");
  await page.getByLabel("Password").fill(ADMIN.password);
  await page.getByRole("button", { name: "Sign in" }).click();
  const chooser = page.getByLabel("Organization", { exact: true }).first();
  await expect(chooser).toBeVisible();
  const original = await chooser.inputValue();
  const other = await chooser.locator("option").evaluateAll((opts, prev) =>
    opts.map(o => (o as HTMLOptionElement).value).find(v => v !== prev), original);
  const loaded = page.waitForRequest(r => r.url().endsWith("/api/v1/me") && r.headers()["x-openduty-org"] === other);
  await chooser.selectOption(other!);
  await loaded;
  await expect(chooser).toHaveValue(other!);
  await page.close();
  const reopened = await context.newPage();
  await reopened.goto("/app/incidents/");
  await expect(reopened.getByLabel("Organization", { exact: true }).first()).toHaveValue(other!);
});

test("email an invitation and revoke it before use", async ({ page }) => {
  const email = uniq("mail") + "@example.test";
  await signedIn(page, "/app/team/");
  await page.getByLabel("Email", { exact: true }).fill(email);
  await page.getByRole("button", { name: "Email invitation" }).click();
  const row = page.getByText(email + " · responder · pending");
  await expect(row).toBeVisible();
  await row.locator("..").getByRole("button", { name: "Revoke invitation" }).click();
  await expect(row).toHaveCount(0);
});

test("choose round robin for a policy group", async ({ page }) => {
  const name = uniq("rotate");
  const schedule = uniq("rotation");
  await call("POST", "/schedules", { name: schedule, timezone: "UTC" });
  await signedIn(page, "/app/services/");
  await page.getByRole("button", { name: "New policy" }).click();
  await page.getByLabel("Name", { exact: true }).fill(name);
  await page.getByLabel("Notify").first().selectOption("user");
  await page.getByText(/Also page at this step/).click();
  await page.getByRole("checkbox", { name: schedule + " · Schedule" }).check();
  await page.getByRole("checkbox", { name: /Round robin/ }).check();
  await page.getByRole("button", { name: "Create" }).click();
  await expect(page.getByText(new RegExp(schedule + ".*round robin"))).toBeVisible();
});
