import { test, expect, type Download, type Page } from "@playwright/test";
import fs from "node:fs";
import { signedIn, signedInAs } from "./helpers";

// The server allows one export of an organization at a time, and the three browser projects share one organization, so
// a press can meet another project's export and be told to try again. That answer is part of the product; wait it out.
async function press(page: Page, button: string): Promise<Download> {
  for (let attempt = 0; attempt < 8; attempt++) {
    const started = page.waitForEvent("download", { timeout: 4000 }).catch(() => null);
    await page.getByRole("button", { name: button }).click();
    const d = await started;
    if (d) return d;
    await expect(page.getByText("An export is already running. Try again in a minute.")).toBeVisible();
    await page.waitForTimeout(500 + attempt * 300);
  }
  throw new Error("the export stayed busy");
}

// The full data export (guides/export.md): an administrator downloads it from the Team page, nobody else is offered it.

test("an administrator downloads the JSON export from the Team page", async ({ page }) => {
  await signedIn(page, "/app/team/");
  await expect(page.getByRole("heading", { name: "Export your data" })).toBeVisible();
  const download = await press(page, "Download JSON");
  expect(download.suggestedFilename()).toMatch(/^openduty-export-.+\.json$/);
  const doc = JSON.parse(fs.readFileSync((await download.path())!, "utf8"));
  expect(doc.format).toBe("openduty-export");
  expect(doc.members.map((m: { email: string }) => m.email)).toContain("admin@e2e.test");
  expect(JSON.stringify(doc)).not.toMatch(/token_hash|fingerprint|secret_enc|session_hash/);
  await expect(page.getByText(/^Downloaded openduty-export-/)).toBeVisible();
});

test("the CSV export is a zip", async ({ page }) => {
  await signedIn(page, "/app/team/");
  const download = await press(page, "Download CSV (zip)");
  expect(download.suggestedFilename()).toMatch(/^openduty-export-.+\.zip$/);
  const head = fs.readFileSync((await download.path())!).subarray(0, 2).toString("latin1");
  expect(head).toBe("PK");
});

test("people who cannot manage the organization are not offered it, and the server refuses them", async ({ page }) => {
  await signedInAs(page, "responder", "/app/team/");
  await expect(page.getByRole("heading", { name: "Team" })).toBeVisible();
  await expect(page.getByRole("heading", { name: "Export your data" })).toHaveCount(0);
  const status = await page.evaluate(async () => {
    const r = await fetch("/api/v1/export", { headers: { Authorization: `Bearer ${window.sessionStorage.getItem("od.token")}` } });
    return r.status;
  });
  expect(status).toBe(403);
});
