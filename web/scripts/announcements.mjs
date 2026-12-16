import { createHash } from "node:crypto";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { chromium, expect } from "@playwright/test";

const fixture = name => readFileSync("../internal/broadcast/testdata/" + name + ".json", "utf8");
const opening = JSON.parse(fixture("opened"));
const vector = JSON.parse(fixture("adr36"));
const origin = "https://status.example.org";
const org = opening.incident_id;
const issuer = origin + "/" + org;
const key = { issuer, key_id: opening.event_id, scheme: "adr36", cosmos_prefix: "cosmos",
  public_key: Buffer.from(vector.publicKey, "base64").toString("hex") };
const payload = { ...opening, issuer, issued_at: 1, expires_at: 2 };
const base = "/api/v1/public/" + org + "/broadcasts";
const browser = await chromium.launch();
try {
  const page = await browser.newPage();
  page.setDefaultTimeout(4000);
  let role = "owner";
  const posts = [], privateReads = [];
  let body;
  await page.route("**/*", route => {
    const req = route.request();
    const url = new URL(req.url());
    const path = url.pathname;
    if (url.origin !== origin) return route.abort();
    if (path.startsWith("/app/")) return route.fulfill({ path: "out/" + path.slice(5) + (path.endsWith("/") ? "index.html" : "") });
    if (path === "/.well-known/openduty/keys") return route.fulfill({ json: { issuer, keys: [key] } });
    if (path === base) return route.fulfill({ json: { events: [{ payload,
      key_id: key.key_id, signature: vector.signature }], next_after: 1 } });
    if (path === base + "/" + opening.event_id + "/verify") return route.fulfill({ json: { valid: false, fresh: false } });
    if (path.startsWith("/api/")) privateReads.push(path);
    if (path === "/api/v1/me") return route.fulfill({ json: { user: { name: "Fixture" }, orgs: [], org_id: org, role, can: { manage: role !== "viewer" } } });
    if (path === "/api/v1/status-pages") return route.fulfill({ json: { status_pages: [] } });
    if (path === "/api/v1/services") return route.fulfill({ json: { services: [] } });
    if (req.method() === "POST") {
      posts.push(path);
      if (path === "/api/v1/broadcasts") {
        body = req.postData();
        return route.fulfill({ json: req.postDataJSON() });
      }
      if (path.startsWith("/api/v1/broadcast-keys")) return route.fulfill({ json: key });
    }
    return route.fulfill({ status: 403, json: { error: "Private fixture" } });
  });
  const manage = origin + "/app/status-pages/";
  await page.goto(manage);
  await page.getByText("Manage signing keys").press("Enter");
  await expect(page.getByText("Rotate", { exact: true })).toBeVisible();
  await page.getByText("Continue from #1").press("Enter");
  await page.getByLabel("Public summary").fill(opening.summary + '\u2028\u2029"\\');
  await page.getByText("Preview announcement").press("Enter");
  const approve = page.getByLabel(/I approve/);
  const publish = page.getByText("Sign and publish");
  await expect(publish).toBeDisabled();
  await expect(approve).toBeFocused();
  await page.keyboard.press("Space");
  await expect(publish).toBeEnabled();
  assert.equal(posts.length, 0);
  await publish.press("Enter");
  await expect(page.getByText(/^Published /)).toBeVisible();
  assert.equal(posts.length, 1);
  assert.ok(body.includes(String.raw`Zürich \u0026 東京 \u003cRPC\u003e 🚨\u2028\u2029\"\\`));
  assert.equal(JSON.parse(body).reviewed, true);
  const raw = fixture("opened").replace(opening.issuer, issuer).replace(String(opening.issued_at), "1").replace(String(opening.expires_at), "2");
  assert.equal(JSON.parse(body).payload.previous_event_hash, createHash("sha256").update(raw).digest("hex"));
  page.on("dialog", dialog => dialog.accept());
  for (const [label, suffix] of [["Create signing key", ""], ["Rotate", "/" + key.key_id + "/rotate"], ["Revoke", "/" + key.key_id + "/revoke"]]) {
    const path = "/api/v1/broadcast-keys" + suffix;
    const response = page.waitForResponse(origin + path);
    await page.getByText(label, { exact: true }).press("Enter");
    await response;
    assert.equal(posts.at(-1), path);
  }
  role = "admin";
  await page.reload();
  await expect(page.getByText("New announcement")).toBeEnabled();
  await expect(page.getByText("Manage signing keys")).toHaveCount(0);
  role = "viewer";
  await page.reload();
  await expect(page.getByText("Signature and verification")).toBeVisible();
  await expect(page.getByText(/New announcement|Manage signing keys|Continue from/)).toHaveCount(0);
  key.revoked_at = "2026-01-01";
  privateReads.length = 0;
  await page.goto(origin + "/app/announcements/?org=" + org);
  await page.getByText("Signature and verification").press("Enter");
  await expect(page.getByText(/Revoked —/)).toBeVisible();
  await expect(page.getByText(/Expired ·/)).toBeVisible();
  await expect(page.getByText(/Server check — invalid/)).toBeVisible();
  assert.deepEqual(privateReads, []);
  console.log("Announcement browser checks passed");
} finally {
  await browser.close();
}
