import { test, expect } from "@playwright/test";
import { signedIn } from "./helpers";

test("with reduced motion asked for, transitions are off and the spinner is slow", async ({ page }) => {
  await page.emulateMedia({ reducedMotion: "reduce" });
  await signedIn(page, "/app/incidents/");
  const r = await page.evaluate(() => {
    const probe = document.createElement("div");
    probe.className = "animate-spin transition-colors";
    document.body.append(probe);
    const s = getComputedStyle(probe);
    const out = { spin: s.animationDuration, transition: s.transitionDuration };
    probe.remove();
    return out;
  });
  expect(parseFloat(r.spin)).toBeGreaterThanOrEqual(3);
  expect(parseFloat(r.transition)).toBeLessThan(0.001);
});

test("without it, the spinner turns at its normal speed", async ({ page }) => {
  await page.emulateMedia({ reducedMotion: "no-preference" });
  await signedIn(page, "/app/incidents/");
  const spin = await page.evaluate(() => {
    const probe = document.createElement("div");
    probe.className = "animate-spin";
    document.body.append(probe);
    const v = getComputedStyle(probe).animationDuration;
    probe.remove();
    return v;
  });
  expect(parseFloat(spin)).toBeLessThanOrEqual(1);
});
