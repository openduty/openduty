import { test, expect } from "@playwright/test";
import { alert, call, service, uniq } from "./api";
import { signedIn } from "./helpers";

test("the editor and incident timeline show the grouping window", async ({ page }) => {
  const svc = await service();
  const name = uniq("group");
  await call("POST", "/alert-rules", { service_id: svc.id, name, action: "apply", group_by: ["$.host"], group_window_seconds: 60 });
  await signedIn(page, "/app/alert-rules/");
  const row = page.getByRole("row").filter({ hasText: name });
  await row.getByText("Edit").click();
  const window = page.getByLabel("Grouping window (seconds)");
  await expect(window).toHaveValue("60");
  await window.fill("300");
  await page.getByRole("button", { name: "Save", exact: true }).click();
  await expect(row).toContainText("300s windows");
  const id = await alert(svc, uniq("down"));
  await page.goto(`/app/incidents/detail/?id=${id}`);
  await expect(page.getByText(/Grouping window: 300s .*exclusive/)).toBeVisible();
});
