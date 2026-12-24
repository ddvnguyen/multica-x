import { expect, test, type Locator, type Page } from "@playwright/test";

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

/**
 * Computed-style probes: each control's colors must be the same in the
 * document and inside the Shadow DOM island. Light-mode design tokens live on
 * `:root`, which matches nothing in a shadow tree unless the sheet is
 * rewritten (`shadowAppearanceCss`) — without the rewrite the island's
 * primary fills, badge tints and diff colors compute to transparent/default.
 */
const STYLE_PROBES: Array<{
  name: string;
  locator: (page: Page) => Locator;
  properties: Array<"backgroundColor" | "color" | "borderColor">;
}> = [
  {
    name: "primary button",
    locator: (page) => page.getByRole("button", { name: "Run AC check" }),
    properties: ["backgroundColor", "color"],
  },
  {
    name: "form submit button",
    locator: (page) => page.getByRole("button", { name: "Send answer" }),
    properties: ["backgroundColor", "color"],
  },
  {
    name: "checked checkbox",
    locator: (page) => page.getByRole("checkbox"),
    properties: ["backgroundColor", "borderColor"],
  },
  {
    name: "success badge",
    locator: (page) => page.getByText("display-only", { exact: true }),
    properties: ["backgroundColor", "color"],
  },
  {
    name: "diff additions",
    locator: (page) => page.getByText("+420", { exact: true }),
    properties: ["color"],
  },
  {
    name: "diff removals",
    locator: (page) => page.getByText("-18", { exact: true }),
    properties: ["color"],
  },
];

async function probeStyles(page: Page) {
  const styles: Record<string, Record<string, string>> = {};
  for (const probe of STYLE_PROBES) {
    const target = probe.locator(page).first();
    await expect(target, probe.name).toBeVisible({ timeout: 30_000 });
    styles[probe.name] = await target.evaluate((element, properties) => {
      const computed = getComputedStyle(element);
      return Object.fromEntries(
        properties.map((property) => [property, computed[property]]),
      );
    }, probe.properties);
  }
  return styles;
}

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

        // M-885 review fix: light-mode design tokens must land inside the
        // Shadow DOM island too, not just in the document rendering.
        const referenceStyles = await probeStyles(reference);
        const islandStyles = await probeStyles(island);
        expect(islandStyles).toEqual(referenceStyles);
        // Reference (document CSS) is the source of truth: a primary control
        // must actually be filled there, or parity would pass trivially with
        // both sides transparent.
        expect(referenceStyles["primary button"]?.backgroundColor).not.toBe(
          "rgba(0, 0, 0, 0)",
        );
        expect(referenceStyles["checked checkbox"]?.backgroundColor).not.toBe(
          "rgba(0, 0, 0, 0)",
        );
        expect(referenceStyles["diff additions"]?.color).not.toBe(
          referenceStyles["diff removals"]?.color,
        );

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
