import { test, expect } from "@playwright/test";
import { base } from "../playwright.config";
import { signedInAs } from "./helpers";

// Linking Telegram from the settings screen without typing a chat id: the person presses Connect, opens the one-time
// link and presses Start (played here by posting the update Telegram would send to the webhook), and the screen then
// offers "Use for pages". The harness has no real Telegram, so the bot's side is the webhook call. Each browser
// project has its own member (tg-<project>, see serve.sh) so they can run in parallel.

const SECRET = "e2e-tg-secret";

async function botSays(tgId: number, chat: "private" | "group", text: string) {
  const r = await fetch(`${base}/webhooks/telegram`, {
    method: "POST",
    headers: { "content-type": "application/json", "x-telegram-bot-api-secret-token": SECRET },
    body: JSON.stringify({ message: { chat: { id: chat === "private" ? tgId : -tgId, type: chat }, from: { id: tgId, username: "e2e_person" }, text } }),
  });
  return (await r.json()) as { text?: string };
}

test("connect Telegram from settings, then use it for pages, with no chat id typed", async ({ page }, info) => {
  const tgId = 7_000_000_000 + Math.floor(Math.random() * 1_000_000);
  await signedInAs(page, `tg-${info.project.name}`, "/app/settings/");
  await page.getByRole("button", { name: "Connect Telegram" }).click();
  const open = page.getByRole("link", { name: "Open Telegram" });
  await expect(open).toBeVisible();
  const href = (await open.getAttribute("href")) ?? "";
  const m = href.match(/^https:\/\/t\.me\/e2e_duty_bot\?start=([A-Za-z0-9_-]{22})$/);
  expect(m, href).not.toBeNull();
  await expect(open).toHaveAttribute("rel", /noopener/);

  // Pressing it in a group links nothing.
  expect((await botSays(tgId, "group", `/start ${m![1]}`)).text).toContain("private chat");
  await expect(page.getByText("Linked as")).toHaveCount(0);

  // In the person's own chat it does, and the open page notices without a reload.
  expect((await botSays(tgId, "private", `/start ${m![1]}`)).text).toMatch(/^Linked\./);
  await expect(page.getByText("@e2e_person")).toBeVisible({ timeout: 15_000 });
  await expect(page.getByRole("button", { name: "Connect Telegram" })).toHaveCount(0);

  await page.getByRole("button", { name: "Use for pages" }).click();
  await expect(page.getByText("Pages arrive here")).toBeVisible();
  await expect(page.getByRole("button", { name: "Use for pages" })).toHaveCount(0);
  await page.reload();
  await expect(page.getByText("Pages arrive here")).toBeVisible();

  // The one-time link is spent.
  expect((await botSays(tgId, "private", `/start ${m![1]}`)).text).toContain("expired or was already used");

  // Unlinking brings the button back.
  await page.getByRole("button", { name: "Unlink" }).click();
  await expect(page.getByRole("button", { name: "Connect Telegram" })).toBeVisible();
});
