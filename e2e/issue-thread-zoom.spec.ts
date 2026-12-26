import { test, expect, type Page } from "@playwright/test";
import { createTestApi, loginAsDefault } from "./helpers";

test("long thread renders rows at 110% UI scale", async ({ page }, testInfo) => {
  test.setTimeout(300_000);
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
    const commentIds: string[] = [];
    // A thread and all its replies are one Virtuoso row, so a thread with
    // replies gives only ~6 rows. Use 200+ top-level comments (oldest first)
    // so the virtualizer has to render rows deep in the list at 110% scale.
    for (let i = 0; i < 220; i++) {
      const c = await api.createComment(
        issue.id,
        `Comment ${i}\n\n${"Variable-height content. ".repeat(4)}`,
      );
      commentIds.push(c.id);
    }
    const lastId = commentIds[commentIds.length - 1];

    await page.goto(`/${slug}/issues/${issue.identifier}`);
    await expect(page.getByText("Comment 0")).toBeVisible({ timeout: 30_000 });
    const container = page.locator(`[data-tab-scroll-root="main:${issue.id}"]`);
    await container.waitFor({ timeout: 30_000 });

    // Scroll to the end of the thread.
    await page.evaluate((id) => {
      const c = document.querySelector<HTMLElement>(`[data-tab-scroll-root="main:${id}"]`)!;
      c.scrollTop = c.scrollHeight;
    }, issue.id);
    await page.waitForTimeout(2000);

    // The last comment must be rendered and inside the viewport (not blank)
    // at 110% UI scale.
    const target = page.locator(`#comment-${lastId}`);
    await expect(target).toBeVisible({ timeout: 20_000 });
    const visible = await page.evaluate(({ issueId, commentId }) => {
      const c = document.querySelector<HTMLElement>(`[data-tab-scroll-root="main:${issueId}"]`)!;
      const t = document.querySelector<HTMLElement>(`#comment-${commentId}`)!;
      const cr = c.getBoundingClientRect();
      const tr = t.getBoundingClientRect();
      return tr.bottom > cr.top && tr.top < cr.bottom && tr.height > 0;
    }, { issueId: issue.id, commentId: lastId });
    expect(visible).toBe(true);

    await page.screenshot({ path: testInfo.outputPath("zoom-110-light.png"), animations: "disabled" });
  } finally {
    await api.cleanup();
  }
});
