// @vitest-environment node
import { describe, expect, it } from "vitest";
import { __setTabGroups, TabInputWebview } from "../../test/vscode";
import { hasMulticaTabs } from "./extension";

describe("hasMulticaTabs (reload vs folder-switch)", () => {
  it("reports no tabs in a fresh window so restore runs", () => {
    __setTabGroups([]);
    expect(hasMulticaTabs()).toBe(false);
  });

  it("reports a rebuilt Multica tab so restore stands down", () => {
    // The runtime reports webview tabs as `mainThreadWebview-<viewType>`
    // (verified in the code-server 4.146.0 bundle), so the bare viewType
    // match never fired and restore duplicated every reload.
    const input = new TabInputWebview("mainThreadWebview-multica.panel");
    __setTabGroups([[{ input }]]);
    expect(hasMulticaTabs()).toBe(true);
    __setTabGroups([]);
  });

  it("ignores other extensions' webviews", () => {
    const input = new TabInputWebview("something.else");
    __setTabGroups([[{ input }]]);
    expect(hasMulticaTabs()).toBe(false);
    __setTabGroups([]);
  });
});
