// @vitest-environment node
import { describe, expect, it } from "vitest";
import { aboutLines } from "./about";

describe("About Multica (M-743 slice 4)", () => {
  it("names the stamped VSIX version and points at the commit", () => {
    const about = aboutLines("0.14.1-26DEC06-1459");
    expect(about.message).toContain("0.14.1-26DEC06-1459");
    expect(about.log).toContain("0.14.1-26DEC06-1459");
  });

  it("falls back to 0.0.0 on an empty version", () => {
    expect(aboutLines("").message).toContain("0.0.0");
  });
});
