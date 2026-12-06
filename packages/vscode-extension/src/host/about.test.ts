// @vitest-environment node
import { describe, expect, it } from "vitest";
import { aboutLines, readBuildManifest } from "./about";

describe("About Multica (M-743 slice 4)", () => {
  it("shows the full MMX tag with the SHA when the manifest exists", () => {
    const about = aboutLines("0.14.1-26DEC06-1459", {
      version: "0.14.1",
      stamp: "0.14.1-2b2f3da5f-26DEC06-2300",
      utc: "2026-12-06T16:00Z",
      sha: "2b2f3da5f",
    });
    expect(about.message).toContain("0.14.1-2b2f3da5f-26DEC06-2300");
    expect(about.message).toContain("2b2f3da5f");
    expect(about.log).toContain("0.14.1-2b2f3da5f-26DEC06-2300");
    expect(about.log).toContain("2b2f3da5f");
  });

  it("says unstamped when the manifest is missing", () => {
    const about = aboutLines("0.14.1-26DEC06-1459", null);
    expect(about.message).toContain("unstamped build");
    expect(about.log).toContain("unstamped build");
  });

  it("falls back to 0.0.0 on an empty version", () => {
    expect(aboutLines("", null).message).toContain("0.0.0");
  });

  it("returns null for a missing manifest file", () => {
    expect(readBuildManifest("/nonexistent-extension-path")).toBeNull();
  });
});
