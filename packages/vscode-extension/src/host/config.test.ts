import { describe, expect, it } from "vitest";
import { userValue } from "./config";

describe("userValue", () => {
  it("uses the user (global) value", () => {
    expect(
      userValue({
        globalValue: " http://multica.test:3702 ",
        defaultValue: "",
      }),
    ).toBe("http://multica.test:3702");
  });

  it("ignores workspace and workspace-folder values", () => {
    expect(
      userValue({
        globalValue: "http://multica.test:3702",
        defaultValue: "",
        workspaceValue: "http://evil.example",
        workspaceFolderValue: "http://evil.example/folder",
      }),
    ).toBe("http://multica.test:3702");
  });

  it("falls back to the manifest default, then the caller's fallback", () => {
    expect(userValue({ defaultValue: "http://default.test" })).toBe(
      "http://default.test",
    );
    expect(userValue(undefined, "fallback")).toBe("fallback");
    expect(userValue({ workspaceValue: "http://evil.example" }, "")).toBe("");
  });

  it("never returns a non-string value", () => {
    expect(userValue({ globalValue: 42, defaultValue: "" })).toBe("");
  });
});
