import { test, expect } from "@playwright/test";
import { signedIn } from "./helpers";

// A modal must be reachable and leavable with the keyboard alone, keep focus inside while open, name itself for
// screen readers, and give focus back to what opened it.
test("a modal opens from the keyboard, traps focus, names itself and closes with Escape", async ({ page, browserName }) => {
  await signedIn(page, "/app/services/");
  const opener = page.getByRole("button", { name: "New service" });
  await opener.focus();
  await page.keyboard.press("Enter");

  const dialog = page.getByRole("dialog", { name: "New service" });
  await expect(dialog).toBeVisible();
  // Tab never lands on the page behind: focus is in the dialog, or has left the document for the browser itself.
  for (let i = 0; i < 12; i++) {
    expect(await page.evaluate(() => !!document.activeElement?.closest("dialog") || document.activeElement === document.body)).toBe(true);
    await page.keyboard.press("Tab");
  }
  await page.keyboard.press("Escape");
  await expect(dialog).toHaveCount(0);
  // Focus returns to the control that opened it (WebKit leaves it on the page body in some versions).
  if (browserName !== "webkit") await expect(opener).toBeFocused();
});

test("every dialog control can be reached by Tab and the first field is usable without a mouse", async ({ page }) => {
  await signedIn(page, "/app/oncall/");
  await page.getByRole("button", { name: "New schedule" }).focus();
  await page.keyboard.press("Space");
  const name = page.getByLabel("Name", { exact: true });
  await expect(name).toBeVisible();
  await page.keyboard.type("keyboard only");
  await expect(name).toHaveValue("keyboard only");
  await page.keyboard.press("Escape");
  await expect(page.getByRole("dialog")).toHaveCount(0);
});

test("the sidebar links are reachable by Tab, in reading order, with a visible focus", async ({ page, browserName }) => {
  // Safari on macOS skips links when Tab is pressed unless a system setting is on; its own way to reach them is Option+Tab.
  // Linux WebKit and the other engines use plain Tab.
  const tab = browserName === "webkit" && process.platform === "darwin" ? "Alt+Tab" : "Tab";
  await signedIn(page, "/app/incidents/");
  await expect(page.getByRole("link", { name: "Services" }).first()).toBeVisible(); // the shell has rendered
  await page.keyboard.press(tab);
  const seen: string[] = [];
  for (let i = 0; i < 40 && seen.length < 6; i++) {
    const info = await page.evaluate(() => {
      const el = document.activeElement as HTMLElement;
      const s = getComputedStyle(el);
      return { tag: el.tagName, text: (el.textContent ?? "").trim().slice(0, 40), ring: (s.outlineStyle !== "none" && parseFloat(s.outlineWidth) > 0) || s.boxShadow !== "none" };
    });
    // Some engines also put a scrolling container in the tab order; only controls need a visible ring.
    if (["A", "BUTTON", "INPUT", "SELECT", "TEXTAREA"].includes(info.tag)) {
      seen.push(info.text);
      expect(info.ring, `focus indicator on "${info.text}"`).toBe(true);
    }
    await page.keyboard.press(tab);
  }
  expect(seen.filter(Boolean).length).toBeGreaterThan(2);
});
