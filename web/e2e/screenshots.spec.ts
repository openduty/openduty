// Regenerates the pictures in guides/img used by the README. It is not part of the normal run:
//   SCREENSHOTS=1 npx playwright test screenshots --project=chromium
// It seeds made-up services and incidents into the throwaway test database, so nothing real is ever pictured.
import { test } from "@playwright/test";
import { alert, call, service } from "./api";
import { signedIn } from "./helpers";
import { base } from "../playwright.config";

const out = (n: string) => `../guides/img/${n}.png`;

test("README screenshots", async ({ page }, testInfo) => {
  test.skip(!process.env.SCREENSHOTS || testInfo.project.name !== "chromium", "only when SCREENSHOTS=1, in Chromium");
  await page.setViewportSize({ width: 1280, height: 760 });
  await page.emulateMedia({ colorScheme: "light", reducedMotion: "reduce" });

  const checkout = await service("Checkout API");
  const worker = await service("Payments worker");
  const portal = await service("Customer portal");
  const a = await alert(checkout, "Checkout API: p95 latency above 2 s for 10 minutes");
  const b = await alert(worker, "Payments worker: queue depth 4,200 and growing");
  const c = await alert(portal, "Customer portal: certificate expires in 6 days", "warning");
  await call("POST", `/incidents/${b}/ack`);
  await call("POST", `/incidents/${a}/notes`, { text: "Rolled back the 14:02 deploy; latency is recovering." });
  await call("POST", `/incidents/${c}/ack`);
  await call("POST", `/incidents/${c}/resolve`, { note: "Certificate renewed." });

  await signedIn(page, "/app/incidents/");
  await page.getByRole("heading", { name: "Incidents" }).waitFor();
  await page.waitForTimeout(500);
  await page.screenshot({ path: out("incidents") });

  const slug = "demo";
  const pg = await call("POST", "/status-pages", { slug, title: "Acme Status", published: true });
  for (const [s, n] of [[checkout, "Checkout"], [worker, "Payments"], [portal, "Customer portal"]] as const) {
    await call("POST", `/status-pages/${pg.id}/components`, { service_id: s.id, display_name: n });
  }
  await call("POST", `/status-pages/${pg.id}/posts`, { title: "Slow checkouts", body: "We rolled back a change and are watching the recovery.", state: "monitoring" });
  await page.setViewportSize({ width: 900, height: 700 });
  await page.goto(`${base}/status/${slug}`);
  await page.screenshot({ path: out("status-page") });
});
