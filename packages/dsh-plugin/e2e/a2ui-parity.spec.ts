import { expect, test } from "@playwright/test";

/**
 * M-883: the trusted A2UI surface renders identically in the document and in
 * the plugin's Shadow DOM island, in light and dark, at in_review height.
 *
 * The viewport is 1440x1400 (>=1300px high) so the captured screenshots
 * double as the AC3 visual evidence. Screenshots land in the Playwright
 * output directory; attach the light/dark island shots to the issue.
 */

const VIEWPORT = { width: 1440, height: 1400 } as const;

const EXPECTED_TEXT = [
  "M-883 trusted A2UI surface",
  "17 passed",
  "Slice 2",
  "display-only",
  "catalog tests",
  "M-883 acceptance evidence",
  "AC1",
  "AC2",
  "AC4",
  "Run AC check",
  "Run note",
  "Send answer",
  "Action probe ready",
];

test.describe("a2ui surface parity", () => {
  for (const theme of ["light", "dark"] as const) {
    test(`populated surface matches in island and document (${theme})`, async ({
      browser,
    }) => {
      const context = await browser.newContext({ viewport: VIEWPORT });
      try {
        const reference = await context.newPage();
        await reference.goto(`/a2ui.html?mode=reference&theme=${theme}`);
        const island = await context.newPage();
        await island.goto(`/a2ui.html?mode=island&theme=${theme}`);

        for (const page of [reference, island]) {
          for (const text of EXPECTED_TEXT) {
            await expect(
              page.getByTestId("a2ui-harness-surface").getByText(text, {
                exact: false,
              }).first(),
              `${text} (${theme}, ${page.url()})`,
            ).toBeVisible({ timeout: 30_000 });
          }
          // Upgraded surface, not a code fallback: no highlighted source.
          expect(
            await page
              .getByTestId("a2ui-harness-surface")
              .locator("code.hljs")
              .count(),
          ).toBe(0);
        }

        // M-885: interactive controls dispatch userActions across the Shadow
        // DOM boundary (prop/context transport, not postMessage).
        for (const page of [reference, island]) {
          await page.getByRole("button", { name: "Run AC check" }).click();
          await page.getByRole("button", { name: "Send answer" }).click();
          const log = page.getByTestId("a2ui-action-log");
          await expect(log).toContainText('"name":"submit"');
          await expect(log).toContainText('"ticket":"M-885"');
          await expect(log).toContainText('"surfaceId":"m-883-demo"');
          await expect(log).toContainText('"name":"answer-ask"');
        }

        await reference.screenshot({
          path: `test-results/a2ui-reference-${theme}.png`,
          fullPage: true,
        });
        await island.screenshot({
          path: `test-results/a2ui-island-${theme}.png`,
          fullPage: true,
        });
      } finally {
        await context.close();
      }
    });
  }
});
