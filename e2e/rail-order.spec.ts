import { test, expect, type Page } from "@playwright/test";
import { RAIL_SPACES } from "../packages/core/paths/spaces";
import { loginAsDefault, reloadAppPage } from "./helpers";

const railOrder = (page: Page) =>
  page
    .locator("[data-slot='app-rail'] [data-rail-item]")
    .evaluateAll((items) => items.map((item) => (item as HTMLElement).dataset.railItem));

async function dragOnto(page: Page, from: string, to: string) {
  const rail = page.locator("[data-slot='app-rail']");
  const source = await rail.locator(`[data-rail-item='${from}']`).boundingBox();
  const target = await rail.locator(`[data-rail-item='${to}']`).boundingBox();
  if (!source || !target) throw new Error("rail item is not on screen");
  await page.mouse.move(source.x + source.width / 2, source.y + source.height / 2);
  await page.mouse.down();
  await page.mouse.move(source.x + source.width / 2, target.y + target.height / 2, { steps: 12 });
  await page.mouse.move(source.x + source.width / 2, target.y + target.height / 2 + 2, { steps: 2 });
  await page.mouse.up();
}

test("rail spaces reorder by drag and keep their order", async ({ page }) => {
  await page.setViewportSize({ width: 1280, height: 900 });
  const slug = await loginAsDefault(page);
  await page.evaluate(() => localStorage.removeItem("multica_rail_order"));
  await reloadAppPage(page);

  expect(await railOrder(page)).toEqual([...RAIL_SPACES]);

  // A drag that starts but moves nothing must not open the space on release.
  const team = await page.locator("[data-slot='app-rail'] [data-rail-item='team']").boundingBox();
  if (!team) throw new Error("rail item is not on screen");
  await page.mouse.move(team.x + team.width / 2, team.y + team.height / 2);
  await page.mouse.down();
  await page.mouse.move(team.x + team.width / 2, team.y + team.height / 2 + 10, { steps: 5 });
  await page.mouse.up();
  await page.waitForTimeout(300);
  expect(await railOrder(page)).toEqual([...RAIL_SPACES]);
  await expect(page).toHaveURL(new RegExp(`/${slug}/issues`));

  // Dropping Team on Work must not also open Team.
  await dragOnto(page, "team", "work");
  expect(await railOrder(page)).toEqual(["team", "work", "docs", "chat", "decisions", "autopilots"]);
  await expect(page).toHaveURL(new RegExp(`/${slug}/issues`));

  await dragOnto(page, "work", "autopilots");
  expect(await railOrder(page)).toEqual(["team", "docs", "chat", "decisions", "autopilots", "work"]);

  await reloadAppPage(page);
  expect(await railOrder(page)).toEqual(["team", "docs", "chat", "decisions", "autopilots", "work"]);

  // A plain click after a drag still works.
  await page.locator("[data-rail-item='work'] a").click();
  await expect(page).toHaveURL(new RegExp(`/${slug}/issues`));
});
