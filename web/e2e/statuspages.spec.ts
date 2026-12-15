import { test, expect } from "@playwright/test";
import { service, uniq } from "./api";
import { signedIn, watchErrors } from "./helpers";

test("a status page is a draft until published, then shows its components to anyone", async ({ page, browser }) => {
  const done = watchErrors(page);
  const svc = await service();
  const title = uniq("Acme Status");
  const slug = uniq("acme").toLowerCase().replace(/[^a-z0-9-]/g, "-");
  await signedIn(page, "/app/status-pages/");

  await page.getByRole("button", { name: "New status page" }).click();
  await page.getByLabel("Title", { exact: true }).fill(title);
  await page.getByLabel("Address", { exact: true }).fill(slug);
  await page.getByRole("button", { name: "Create" }).click();
  // This page's card: the innermost block that holds both its title and a Components section (other tests add pages too).
  const both = `.//section[@aria-label='Components'] and contains(., '${title}')`;
  const card = page.locator(`xpath=//div[${both} and not(.//div[${both}])]`);
  await expect(card.getByText("Draft")).toBeVisible();
  const section = card.getByRole("region", { name: "Components" });
  await section.getByLabel("Service").selectOption({ label: svc.name });
  await section.getByLabel("Public name").fill("Checkout");
  await section.getByRole("button", { name: "Add" }).first().click();
  await expect(section.locator("li", { hasText: "Checkout" })).toBeVisible(); // the component's row (the badge picker also lists it)

  const url = `/status/${slug}`;
  // A visitor with no session: not there while unpublished.
  const visitor = await (await browser.newContext({ baseURL: page.url().split("/app")[0] })).newPage();
  expect((await visitor.goto(url))?.status()).toBe(404);

  await card.getByRole("button", { name: "Publish" }).click();
  await expect(card.getByText("Published", { exact: true })).toBeVisible();
  const res = await visitor.goto(url);
  expect(res?.status()).toBe(200);
  await expect(visitor.getByText(title)).toBeVisible();
  await expect(visitor.getByText("Checkout")).toBeVisible();
  await visitor.context().close();
  done();
});
