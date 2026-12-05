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
});
