import { expect, test } from "@playwright/test";
import { call, uniq } from "./api";
import { signedIn } from "./helpers";

test("edit a round-robin policy and release its schedule for deletion", async ({ page }) => {
  const schedule = uniq("rotation");
  const { id } = await call("POST", "/schedules", { name: schedule });
  const name = uniq("policy");
  const member = (await call("GET", "/members")).members[0];
  const step = {
    delay_seconds: 30, target_kind: "user", target_id: member.id, routing: "round_robin",
    additional_targets: [{ target_kind: "schedule", target_id: id }],
  };
  const policy = await call("POST", "/escalation-policies", { name, repeat_count: 2, steps: [step] });

  await signedIn(page, "/app/oncall/");
  const rotation = page.getByRole("listitem").filter({ hasText: schedule });
  const remove = rotation.getByRole("button", { name: "Delete", exact: true });
  page.once("dialog", d => d.accept());
  await remove.click();
  await expect(page.getByText(/schedule is targeted by .*escalation policy step/)).toBeVisible();
  await expect(rotation).toBeVisible();

  await page.goto("/app/services/");
  const row = page.getByRole("listitem").filter({ hasText: name });
  await row.getByRole("button", { name: "Edit" }).click();
  await expect(page.getByLabel("Repeat the whole policy")).toHaveValue("2");
  await page.getByText(/Also page at this step/).click();
  await expect(page.getByRole("checkbox", { name: schedule + " · Schedule" })).toBeChecked();
  await expect(page.getByRole("checkbox", { name: /Round robin/ })).toBeChecked();
  const renamed = name + "-edited";
  await page.getByLabel("Name", { exact: true }).fill(renamed);
  await page.getByLabel("Wait (min)").fill("3");
  await page.getByRole("button", { name: "Save" }).click();
  await expect(row).toContainText(renamed);
  const list = (await call("GET", "/escalation-policies")).escalation_policies;
  expect(list.find((p: { id: string }) => p.id === policy.id)).toMatchObject({
    name: renamed, repeat_count: 2, steps: [{ ...step, delay_seconds: 180 }],
  });

  const deletePolicy = row.getByRole("button", { name: "Delete" });
  page.once("dialog", d => d.dismiss());
  await deletePolicy.click();
  await expect(row).toBeVisible();
  page.once("dialog", d => d.accept());
  await deletePolicy.click();
  await expect(row).toHaveCount(0);

  await page.goto("/app/oncall/");
  page.once("dialog", d => d.dismiss());
  await remove.click();
  await expect(rotation).toBeVisible();
  page.once("dialog", d => d.accept());
  await remove.click();
  await expect(rotation).toHaveCount(0);
});

test("a service blocks deletion of its policy", async ({ page }) => {
  const name = uniq("in-use");
  const member = (await call("GET", "/members")).members[0];
  const policy = await call("POST", "/escalation-policies", {
    name, steps: [{ delay_seconds: 0, target_kind: "user", target_id: member.id }],
  });
  const slug = uniq("svc");
  await call("POST", "/services", { name: slug, slug, escalation_policy_id: policy.id });
  await signedIn(page, "/app/services/");
  const row = page.getByRole("listitem").filter({ hasText: name }).filter({ hasText: "repeats" });
  page.once("dialog", d => d.accept());
  await row.getByRole("button", { name: "Delete" }).click();
  await expect(page.getByText(/policy is used by .*service/)).toBeVisible();
  await expect(row).toBeVisible();
});

test("a channel needs a human fallback and stays in simultaneous mode", async ({ page }) => {
  const name = uniq("channel policy");
  const channel = uniq("ops");
  const { id } = await call("POST", "/escalation-channels", { name: channel, url: "https://hooks.slack.com/services/T/B/fixture" });
  await signedIn(page, "/app/services/");
  await page.getByRole("button", { name: "New policy" }).click();
  await page.getByLabel("Name", { exact: true }).fill(name);
  await page.getByLabel("Notify").first().selectOption("channel");
  await page.getByLabel("Who", { exact: true }).first().selectOption(id);
  await expect(page.getByRole("button", { name: "Create" })).toBeDisabled();
  await page.getByText(/Also page at this step/).click();
  await page.getByRole("checkbox", { name: /· Person/ }).first().check();
  await expect(page.getByRole("checkbox", { name: /Round robin/ })).toHaveCount(0);
  await page.getByRole("button", { name: "Create" }).click();
  const row = page.getByRole("listitem").filter({ hasText: name });
  await expect(row).toContainText(channel);
  await row.getByRole("button", { name: "Edit" }).click();
  await expect(page.getByLabel("Who", { exact: true }).first()).toHaveValue(id);
  await page.getByText(/Also page at this step/).click();
  await expect(page.getByRole("checkbox", { name: /· Person/ }).first()).toBeChecked();
});
