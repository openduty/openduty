import { test, expect } from "@playwright/test";
import { alert, service, uniq } from "./api";
import { signedInAs, type Role } from "./helpers";

// What each role is shown. The server refuses the rest (see the authorization tests in Go); these check that the
// screen does not offer what would be refused, and that nothing needed is hidden.
const adminButtons: [string, string, string][] = [
  ["/app/checks/", "New check", "Checks"],
  ["/app/maintenance/", "Schedule maintenance", "Maintenance"],
  ["/app/changes/", "Add change", "Changes"],
  ["/app/agents/", "Enrol agent", "Agents"],
  ["/app/services/", "New service", "Services"],
];

for (const role of ["viewer", "responder"] as Role[]) {
  test(`a ${role} is not offered administration`, async ({ page }) => {
    for (const [path, button, heading] of adminButtons) {
      await signedInAs(page, role, path);
      await expect(page.getByRole("heading", { name: heading, exact: true }).first()).toBeVisible();
      await expect(page.getByRole("button", { name: button })).toHaveCount(0);
    }
    await signedInAs(page, role, "/app/audit/");
    await expect(page.getByText("Admins only")).toBeVisible();
    await signedInAs(page, role, "/app/automation/");
    await expect(page.getByText("Administrators manage automation agents.")).toBeVisible();
    await signedInAs(page, role, "/app/team/");
    await expect(page.getByRole("combobox", { name: /Role of/ })).toHaveCount(0);
  });
}

test("an admin is offered administration", async ({ page }) => {
  for (const [path, button] of adminButtons) {
    await signedInAs(page, "admin", path);
    await expect(page.getByRole("button", { name: button })).toBeVisible();
  }
  await signedInAs(page, "admin", "/app/team/");
  await expect(page.getByRole("combobox", { name: /Role of responder-member@e2e.test/ })).toBeVisible(); // first page of the team table (10 a page)
});

test("a viewer can read an incident but not act on it", async ({ page }) => {
  const title = uniq("viewer reads");
  const id = await alert(await service(), title);
  await signedInAs(page, "viewer", `/app/incidents/detail/?id=${id}`);
  await expect(page.getByRole("heading", { name: title })).toBeVisible();
  for (const name of ["Acknowledge", "Resolve", "Snooze"]) await expect(page.getByRole("button", { name })).toHaveCount(0);
});

test("a responder can acknowledge and resolve", async ({ page }) => {
  const id = await alert(await service(), uniq("responder acts"));
  await signedInAs(page, "responder", `/app/incidents/detail/?id=${id}`);
  await page.getByRole("button", { name: "Acknowledge" }).click();
  await expect(page.getByText("Acknowledged").first()).toBeVisible();
  await page.getByRole("button", { name: "Resolve" }).click();
  await expect(page.getByText("Resolved").first()).toBeVisible();
});

test("an admin changes a member's role and it takes effect", async ({ page }, info) => {
  await signedInAs(page, "admin", "/app/team/");
  // A member per browser, so tests running in parallel never see their role change.
  const sel = page.getByRole("combobox", { name: `Role of target-${info.project.name}-member@e2e.test` });
  await sel.selectOption("responder");
  await expect(page.getByText("Role changed")).toBeVisible();
  await expect(sel).toHaveValue("responder");
  await sel.selectOption("viewer");
  await expect(sel).toHaveValue("viewer");
});
