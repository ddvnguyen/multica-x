import { describe, expect, it } from "vitest";
import { machineValue } from "./config";

describe("machineValue", () => {
  it("uses the user (global) value", () => {
    expect(
      machineValue({
        globalValue: " http://multica.test:3702 ",
        defaultValue: "",
      }),
    ).toBe("http://multica.test:3702");
  });

  it("ignores workspace and workspace-folder values", () => {
    expect(
      machineValue({
        globalValue: "http://multica.test:3702",
        defaultValue: "",
        workspaceValue: "http://evil.example",
        workspaceFolderValue: "http://evil.example/folder",
      }),
    ).toBe("http://multica.test:3702");
  });

  it("falls back to the manifest default, then the caller's fallback", () => {
    expect(machineValue({ defaultValue: "http://default.test" })).toBe(
      "http://default.test",
    );
    expect(machineValue(undefined, "fallback")).toBe("fallback");
    expect(machineValue({ workspaceValue: "http://evil.example" }, "")).toBe("");
  });

  it("never returns a non-string value", () => {
    expect(machineValue({ globalValue: 42, defaultValue: "" })).toBe("");
  });
});
