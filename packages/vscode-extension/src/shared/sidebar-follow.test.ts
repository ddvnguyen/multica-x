// @vitest-environment node
import { describe, expect, it } from "vitest";
import { followArea, routePath } from "./routes";
import type { RouteDescriptor } from "./protocol";

function tabKey(slug: string, route: RouteDescriptor | null): string {
  return `${slug}:${route === null ? "" : routePath("w", route)}`;
}

// The side bar's area for a tab: the decisions tab opens a panel-less view,
// so it never pulls the side bar along.
function areaForTab(route: RouteDescriptor | null): "work" | "docs" | null {
  if (route === null) return null;
  if (route.view === "decisions") return null;
  if (route.view === "board" || route.view === "inbox") return "work";
  return "docs";
}

describe("sidebar follow logic (M-740 round 4, review item 1)", () => {
  it("stays on the pressed area when the same tab re-reports", () => {
    const route: RouteDescriptor = { view: "board" };
    const key = tabKey("moct", route);
    // The board tab opens: the panel follows it.
    const opened = followArea("work", areaForTab(route), key, null);
    expect(opened.area).toBe("work");
    // The user presses Docs: the panel switches and the press wins over
    // every re-report of the still-open board tab.
    const rereport = followArea("docs", areaForTab(route), key, opened.lastTabKey);
    expect(rereport.area).toBe("docs");
    expect(rereport.lastTabKey).toBe(key);
  });

  it("follows a new tab even in the same area", () => {
    const first: RouteDescriptor = { view: "issue", issueId: "M-1" };
    const firstKey = tabKey("moct", first);
    const opened = followArea("work", "work", firstKey, null);
    expect(opened.area).toBe("work");
    // A second issue tab reports: same area, different tab — the side bar
    // re-anchors to it (highlight follows the new row).
    const second: RouteDescriptor = { view: "issue", issueId: "M-2" };
    const secondKey = tabKey("moct", second);
    const moved = followArea(opened.area, "work", secondKey, opened.lastTabKey);
    expect(moved.lastTabKey).toBe(secondKey);
  });

  it("never follows a tab with no panel area", () => {
    const route: RouteDescriptor = { view: "decisions" };
    const result = followArea("docs", areaForTab(route), tabKey("moct", route), null);
    expect(result.area).toBe("docs");
    expect(result.lastTabKey).toBeNull();
  });
});
