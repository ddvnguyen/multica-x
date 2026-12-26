import { test, expect, type Page } from "@playwright/test";
import { createTestApi, loginAsDefault } from "./helpers";

test("long thread renders rows at 110% UI scale", async ({ page }, testInfo) => {
  test.setTimeout(180_000);
  await page.addInitScript(() => {
    localStorage.setItem(
      "multica_appearance",
      JSON.stringify({ state: { uiScale: 110 }, version: 0 }),
    );
  });

  const api = await createTestApi();
  try {
    const slug = await loginAsDefault(page);
    await expect(page.locator("[data-ui-scale]").first()).toHaveCSS("zoom", "1.1");

    const issue = await api.createIssue("Zoom thread render", { description: "Short description." });
    for (let i = 0; i < 5; i++) await api.createComment(issue.id, `Outer comment ${i}`);
    const root = await api.createComment(issue.id, "Long discussion root");
    let targetId = "";
    for (let i = 0; i < 120; i++) {
      const reply = await api.createComment(issue.id, `Reply ${i}\n\n${"Variable-height content. ".repeat(4)}`, root.id);
      if (i === 100) targetId = reply.id;
    }

    await page.goto(`/${slug}/issues/${issue.identifier}`);
    await expect(page.getByText("Long discussion root")).toBeVisible();
    const container = page.locator(`[data-tab-scroll-root="main:${issue.id}"]`);
    await container.waitFor();

    // Scroll to the end of the thread, then back up a bit.
    await page.evaluate((id) => {
      const c = document.querySelector<HTMLElement>(`[data-tab-scroll-root="main:${id}"]`)!;
      c.scrollTop = c.scrollHeight;
    }, issue.id);
    await page.waitForTimeout(1000);

    // A deep reply must be rendered and visible (not blank) at 110% scale.
    const target = page.locator(`#comment-${targetId}`);
    await expect(target).toBeVisible({ timeout: 15_000 });
    const visible = await page.evaluate((id) => {
      const c = document.querySelector<HTMLElement>(`[data-tab-scroll-root="main:${id}"]`)!;
      const t = document.querySelector<HTMLElement>(`#comment-${id}`)!;
      const cr = c.getBoundingClientRect();
      const tr = t.getBoundingClientRect();
      return tr.bottom > cr.top && tr.top < cr.bottom && tr.height > 0;
    }, targetId);
    expect(visible).toBe(true);

    await page.screenshot({ path: testInfo.outputPath("zoom-110-light.png"), animations: "disabled" });
  } finally {
    await api.cleanup();
  }
});