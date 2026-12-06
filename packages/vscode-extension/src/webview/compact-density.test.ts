// @vitest-environment node
import { beforeEach, describe, expect, it, vi } from "vitest";
import { applyCompactDensityOnce, resetCompactDensityOnce } from "./compact-density";

// The store reaches the webview only through fork-core; stub it at the seam.
const state = {
  density: "default" as string,
  set: vi.fn((patch: { density: string }) => {
    state.density = patch.density;
  }),
};
vi.mock("../fork-core", () => ({
  useAppearanceStore: { getState: () => state },
  AppearanceSync: () => null,
}));

function narrow() {
  vi.stubGlobal("window", {
    matchMedia: () => ({ matches: true, addEventListener: () => {}, removeEventListener: () => {} }),
  });
}

function wide() {
  vi.stubGlobal("window", {
    matchMedia: () => ({ matches: false, addEventListener: () => {}, removeEventListener: () => {} }),
  });
}

beforeEach(() => {
  resetCompactDensityOnce();
  state.density = "default";
  state.set.mockClear();
  vi.unstubAllGlobals();
});

describe("compact density for narrow splits (M-743 slice 4)", () => {
  it("switches a narrow default document to compact", () => {
    narrow();
    applyCompactDensityOnce();
    expect(state.density).toBe("compact");
    expect(state.set).toHaveBeenCalledWith({ density: "compact" });
  });

  it("runs once per document", () => {
    narrow();
    applyCompactDensityOnce();
    state.set.mockClear();
    applyCompactDensityOnce();
    expect(state.set).not.toHaveBeenCalled();
  });

  it("leaves a wide document alone", () => {
    wide();
    applyCompactDensityOnce();
    expect(state.set).not.toHaveBeenCalled();
  });

  it("never clobbers an explicit comfortable choice", () => {
    state.density = "comfortable";
    narrow();
    applyCompactDensityOnce();
    expect(state.set).not.toHaveBeenCalled();
    expect(state.density).toBe("comfortable");
  });
});
