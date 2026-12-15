import { expect, test } from "@playwright/test";
import { call, uniq } from "./api";
import { signedIn } from "./helpers";

test("an escalation policy can try an automation agent first, but must end with a person", async ({ page }) => {
  await call("POST", "/automation-agents", { name: uniq("tri").slice(0, 30).toLowerCase().replace(/[^a-z0-9-]/g, "-"), role: "responder", scopes: ["read", "note"] });
  await signedIn(page, "/app/services/");
  await page.getByRole("button", { name: "New policy" }).click();
  const name = uniq("agent first");
  await page.getByLabel("Name", { exact: true }).fill(name);
  await page.getByLabel("Notify").first().selectOption({ label: "Automation agent (tries first, pages no one)" });
  await expect(page.getByText("The last step must be a person or a schedule.", { exact: true })).toBeVisible();
  await expect(page.getByRole("button", { name: "Create" })).toBeDisabled();
  await page.getByRole("button", { name: "Add step" }).click();
  await expect(page.getByRole("button", { name: "Create" })).toBeEnabled();
  await page.getByRole("button", { name: "Create" }).click();
  await expect(page.getByText(name)).toBeVisible();
  const list = (await call("GET", "/escalation-policies")).escalation_policies as { name: string; steps: { target_kind: string }[] }[];
  expect(list.find((p) => p.name === name)?.steps.map((s) => s.target_kind)).toEqual(["agent", "user"]);
});

// A new organization has no schedules. The form used to start on "Schedule" with an empty list, so Create sent no
// target and the server answered "step 0: target_id is not a valid id". Reproduced by answering the schedule list empty.
test.describe("an organization with no schedules yet", () => {
  test.beforeEach(async ({ page }) => {
    await page.route("**/api/v1/schedules", (r) => (r.request().method() === "GET" ? r.fulfill({ json: { schedules: [] } }) : r.continue()));
  });

  test("the first step starts on a person, and the policy can be created", async ({ page }) => {
    await signedIn(page, "/app/services/");
    await page.getByRole("button", { name: "New policy" }).click();
    const name = uniq("owner first");
    await page.getByLabel("Name", { exact: true }).fill(name);
    await expect(page.getByLabel("Notify").first()).toHaveValue("user");
    await expect(page.getByLabel("Who", { exact: true }).first().locator("option")).not.toHaveCount(0);
    await expect(page.getByRole("button", { name: "Create" })).toBeEnabled();
    await page.getByRole("button", { name: "Create" }).click();
    await expect(page.getByText(name)).toBeVisible();
    const list = (await call("GET", "/escalation-policies")).escalation_policies as { name: string; steps: { target_kind: string }[] }[];
    expect(list.find((p) => p.name === name)?.steps.map((s) => s.target_kind)).toEqual(["user"]);
  });

  test("choosing Schedule when there are none says so and does not send an empty target", async ({ page }) => {
    await signedIn(page, "/app/services/");
    await page.getByRole("button", { name: "New policy" }).click();
    await page.getByLabel("Name", { exact: true }).fill(uniq("no sched"));
    await page.getByLabel("Notify").first().selectOption("schedule");
    await expect(page.getByText(/no schedules: create one under Schedules, or choose Person/)).toBeVisible();
    await expect(page.getByRole("button", { name: "Create" })).toBeDisabled();
    await page.getByLabel("Notify").first().selectOption("user");
    await expect(page.getByRole("button", { name: "Create" })).toBeEnabled();
  });
});

test("one escalation step can page a person and a schedule together", async ({ page }) => {
  const name = uniq("simultaneous");
  const schedule = uniq("parallel rotation");
  await call("POST", "/schedules", { name: schedule, timezone: "UTC" });
  await signedIn(page, "/app/services/");
  await page.getByRole("button", { name: "New policy" }).click();
  await page.getByLabel("Name", { exact: true }).fill(name);
  await page.getByLabel("Notify").first().selectOption("user");
  await page.getByText(/Also page at this step/).click();
  await page.getByRole("checkbox", { name: schedule + " · Schedule" }).check();
  await page.getByRole("button", { name: "Create" }).click();
  await expect(page.getByText(name)).toBeVisible();
  await expect(page.getByText(new RegExp("Step 1.*" + schedule))).toBeVisible();
});
