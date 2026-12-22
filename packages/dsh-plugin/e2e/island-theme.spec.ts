import { expect, test, type Page } from "@playwright/test";

/**
 * An installed theme must paint the island in both modes, and only the island.
 * jsdom does not resolve `:host()` cascades, so this needs a real browser.
 */

// Comments with commas and a shared light/dark block, as published themes write.
const CSS = `
/* Shape and type, shared by both modes. */
.theme-light,
.theme-dark { --font-ui: Georgia; --radius: 3px; }
.theme-light { --page-canvas: rgb(250, 240, 230); }
.theme-dark { --page-canvas: rgb(20, 40, 60); }
.theme-dark[data-theme-option-tint="warm"] { --brand: rgb(200, 100, 0); }
`;

const THEME = {
  apiVersion: 1,
  id: "e2e-theme",
  name: "E2E theme",
  version: "1.0.0",
  options: [
    {
      id: "tint",
      type: "select",
      label: "Tint",
      default: "warm",
      choices: [
        { value: "warm", label: "Warm", swatch: "#c86400" },
        { value: "cool", label: "Cool", swatch: "#0064c8" },
      ],
    },
  ],
  css: CSS,
  assets: {},
};

async function open(page: Page, colorScheme: "light" | "dark") {
  await page.emulateMedia({ colorScheme });
  await page.addInitScript((theme) => {
    localStorage.setItem(
      "multica.dsh.multica_appearance",
      JSON.stringify({ state: { theme: theme.id }, version: 0 }),
    );
    localStorage.setItem(
      "multica.dsh.multica_installed_themes",
      JSON.stringify({ state: { themes: [theme], folders: {}, fromStore: {} }, version: 0 }),
    );
  }, THEME);
  await page.goto("/route.html?route=board");
  // Wait for island to mount instead of requiring settings UI
  await page.waitForFunction(() => {
    const hostFn = window.__islandHost;
    if (typeof hostFn !== "function") return false;
    const host = hostFn();
    return host !== null && host !== undefined && host.shadowRoot !== null;
  }, { timeout: 30_000 });
}

/** Computed values on every surface the island paints, plus the shell's document. */
function read(page: Page) {
  return page.evaluate(() => {
    const pick = (el: Element) => {
      const style = getComputedStyle(el);
      return {
        canvas: style.getPropertyValue("--page-canvas").trim(),
        radius: style.getPropertyValue("--radius").trim(),
        font: style.fontFamily.split(",")[0],
      };
    };
    const hosts = [...document.querySelectorAll("*")].filter((el) => el.shadowRoot !== null);
    const find = (selector: string) =>
      hosts.map((el) => el.shadowRoot!.querySelector(selector)).find((el) => el !== null)!;
    return {
      surface: pick(find(".multica-island-surface")),
      popups: pick(find(".multica-island-portals")),
      brand: getComputedStyle(find(".multica-island-surface")).getPropertyValue("--brand").trim(),
      shell: {
        canvas: getComputedStyle(document.documentElement).getPropertyValue("--page-canvas"),
        theme: document.documentElement.getAttribute("data-theme"),
        className: document.documentElement.className,
      },
    };
  });
}

const untouched = { canvas: "", theme: null, className: "" };
const painted = (canvas: string) => ({ canvas, radius: "3px", font: "Georgia" });

for (const [mode, canvas] of [
  ["light", "rgb(250, 240, 230)"],
  ["dark", "rgb(20, 40, 60)"],
] as const) {
  test(`paints the island with the installed theme in ${mode} mode`, async ({ page }) => {
    await open(page, mode);
    const seen = await read(page);
    expect(seen.surface).toEqual(painted(canvas));
    expect(seen.popups).toEqual(painted(canvas));
    if (mode === "dark") expect(seen.brand).toBe("rgb(200, 100, 0)");
    expect(seen.shell).toEqual(untouched);
  });
}

test("theme mode switching repaints the island without touching the shell", async ({ page }) => {
  // Start in light mode
  await open(page, "light");
  expect((await read(page)).surface.canvas).toBe("rgb(250, 240, 230)");
  expect((await read(page)).shell).toEqual(untouched);

  // Switch to dark mode via the island's own theme key (simulating the Mode setting)
  await page.evaluate(() => {
    localStorage.setItem("multica.dsh.theme", "dark");
  });
  await page.reload();
  await page.waitForFunction(() => {
    const hostFn = window.__islandHost;
    if (typeof hostFn !== "function") return false;
    const host = hostFn();
    return host !== null && host !== undefined && host.shadowRoot !== null;
  }, { timeout: 30_000 });

  // Island should now be dark, shell untouched
  await expect.poll(async () => (await read(page)).surface.canvas).toBe("rgb(20, 40, 60)");
  expect((await read(page)).popups).toEqual(painted("rgb(20, 40, 60)"));
  expect((await read(page)).shell).toEqual(untouched);
});

test("inner .dark containers get dark tokens in light mode", async ({ page }) => {
  await open(page, "light");

  const result = await page.evaluate(() => {
    const hostFn = window.__islandHost;
    const host = typeof hostFn === "function" ? hostFn() : null;
    const root = host?.shadowRoot;
    const surface = root?.querySelector(".multica-island-surface") as HTMLElement | null;
    if (!root || !surface) return null;

    // Append the forced-dark container INSIDE the island surface.
    const innerDark = document.createElement("div");
    innerDark.className = "dark text-foreground";
    surface.appendChild(innerDark);

    const innerColor = getComputedStyle(innerDark).color;
    const surfaceColor = getComputedStyle(surface).color;
    const surfaceForeground = getComputedStyle(surface).getPropertyValue("--foreground").trim();
    const innerForeground = getComputedStyle(innerDark).getPropertyValue("--foreground").trim();

    return { innerColor, surfaceColor, surfaceForeground, innerForeground };
  });

  expect(result).not.toBeNull();
  // Forced-dark inner container renders with the dark-mode foreground (light text).
  expect(result!.innerForeground).toMatch(/0\.9/);
  expect(result!.innerColor).not.toBe(result!.surfaceColor);
  // Surface wrapper keeps the light-mode foreground (not the default dark token).
  expect(result!.surfaceForeground).toMatch(/0\.1/);
});
