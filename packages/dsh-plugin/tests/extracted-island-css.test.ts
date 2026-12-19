import { afterEach, describe, expect, it, vi } from "vitest";

// The shape Vite emits for the editor's shell.css (minified, with rules).
const extractedCss =
  ".bubble-menu{background:var(--popover)}.link-hover-card{background:var(--popover)}";

afterEach(() => {
  vi.unstubAllGlobals();
  vi.resetModules();
});

describe("island editor chrome CSS (M-1027)", () => {
  it("carries the extracted bubble menu and link hover card rules", async () => {
    vi.stubGlobal("__MMX_EXTRACTED_CSS__", extractedCss);
    vi.resetModules();
    const { ISLAND_CSS } = await import("../src/client/popup-seat");
    expect(ISLAND_CSS).toMatch(/\.bubble-menu\s*\{/);
    expect(ISLAND_CSS).toMatch(/\.link-hover-card\s*\{/);
  });

  it("rewrites document-only selectors from the extracted sheet", async () => {
    vi.stubGlobal("__MMX_EXTRACTED_CSS__", ":root{--editor:red}");
    vi.resetModules();
    const { composeIslandCss } = await import("../src/client/popup-seat");
    expect(composeIslandCss(":root{--editor:red}")).toContain(":host{--editor:red}");
  });
});
