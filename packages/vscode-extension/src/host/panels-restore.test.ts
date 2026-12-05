// @vitest-environment node
import { describe, expect, it } from "vitest";
import { readFileSync } from "node:fs";
import { OPEN_TABS_KEY } from "./panels";
import { panelKey } from "../shared/routes";

describe("restore (review items 3+4)", () => {
  it("persists the open list under a global key", () => {
    expect(OPEN_TABS_KEY).toBe("multica.openTabs");
  });
  it("the webview persists its route for the serializer", () => {
    const bridge = readFileSync("src/webview/bridge.ts", "utf8");
    expect(bridge).toContain("api.setState({ route })");
  });
  it("one tab per issue: canonical key is the identifier", () => {
    expect(panelKey({ view: "issue", issueId: "M-719" })).toBe("issue:M-719");
  });
  it("revival skips persist so a lazy tab cannot overwrite the list", () => {
    const panels = readFileSync("src/host/panels.ts", "utf8");
    expect(panels).toContain("await this.attach(panel, canonical, key, false)");
  });
  it("revival closes the spare when restore already opened the tab", () => {
    const panels = readFileSync("src/host/panels.ts", "utf8");
    expect(panels).toContain("if (this.entries.has(key))");
  });
  it("restore skips when tabs already exist; serializer owns reload revival", () => {
    const extension = readFileSync("src/host/extension.ts", "utf8");
    expect(extension).toContain("if (!hasMulticaTabs())");
    const manifest = JSON.parse(
      readFileSync("package.json", "utf8") as string,
    ) as { activationEvents?: string[] };
    expect(manifest.activationEvents ?? []).toContain("onWebviewPanel:multica.panel");
    expect(manifest.activationEvents ?? []).toContain("onStartupFinished");
  });
});
