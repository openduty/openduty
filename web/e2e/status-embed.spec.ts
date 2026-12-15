import { expect, test } from "@playwright/test";
import { base } from "../playwright.config";
import { call, service, uniq } from "./api";
import { signedIn } from "./helpers";

test("a public status page offers badge and widget snippets, and the widget shows its state on another page", async ({ page }) => {
  const svc = await service();
  const slug = uniq("embed").toLowerCase().replace(/[^a-z0-9-]/g, "-");
  const pg = await call("POST", "/status-pages", { slug, title: "Embed Status", published: true });
  await call("POST", `/status-pages/${pg.id}/components`, { service_id: svc.id, display_name: "Web & API" });

  await signedIn(page, "/app/status-pages/");
  // The column of this page that holds the snippets (other pages from other tests are listed too).
  const card = page.locator("section", { has: page.locator(`input[value*="/status/${slug}/"]`) });
  await expect(card.getByLabel("Badge for a README (Markdown)")).toHaveValue(new RegExp(`/status/${slug}/badge\\.svg\\)`));
  await expect(card.getByLabel(/^Widget/)).toHaveValue(`<script src="${base}/status/${slug}/widget.js" async></script>`);
  // Choosing one component puts it, encoded, in the snippets.
  await card.getByLabel("Show").selectOption("Web & API");
  await expect(card.getByLabel("Badge for a README (Markdown)")).toHaveValue(/badge\.svg\?component=Web%20%26%20API/);

  // A page that includes the widget gets a frame showing the state. (It is served from the same address through a
  // route: a browser refuses to load a script from a loopback address into a page it did not get from there.)
  await page.route(`${base}/embedder`, (r) => r.fulfill({ contentType: "text/html", body: `<p>my site</p><script src="${base}/status/${slug}/widget.js"></script><img id="b" src="${base}/status/${slug}/badge.svg">` }));
  await page.goto(`${base}/embedder`);
  const frame = page.frameLocator("iframe[title='Service status']");
  await expect(frame.getByRole("link")).toContainText("Embed Status: operational");
  await expect(page.locator("iframe[title='Service status']")).toHaveAttribute("sandbox", /allow-popups/);
  // The badge is an image that renders in a browser.
  await expect.poll(() => page.locator("#b").evaluate((i: HTMLImageElement) => i.naturalWidth)).toBeGreaterThan(40);
});
