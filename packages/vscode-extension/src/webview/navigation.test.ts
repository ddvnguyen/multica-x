// @vitest-environment node
import { beforeEach, describe, expect, it, vi } from "vitest";
import type { RouteDescriptor } from "../shared/protocol";

const post = vi.fn();
vi.mock("./bridge", () => ({ post: (message: unknown) => post(message) }));

const { createPanelNavigation } = await import("./navigation");

/**
 * Drive the navigation adapter the way the fork's pages do (M-741 slice 2
 * review): push, replace and the query-free `pathname` they build URLs from.
 */
function adapter(initial: RouteDescriptor) {
  let route = initial;
  const setRoute = vi.fn((next: RouteDescriptor) => {
    route = next;
  });
  const navigation = createPanelNavigation({
    slug: "moct",
    serverUrl: "https://multica.example",
    getRoute: () => route,
    setRoute,
  });
  return { navigation, setRoute, route: () => route };
}

beforeEach(() => {
  post.mockClear();
});

describe("navigation.pathname", () => {
  it("is query-free, so a page's `${pathname}?tab=…` stays one query", () => {
    const { navigation } = adapter({ view: "page", path: "settings", query: "tab=members" });
    expect(navigation.pathname).toBe("/moct/settings");
    expect(navigation.searchParams.get("tab")).toBe("members");
    expect(`${navigation.pathname}?tab=tokens`).toBe("/moct/settings?tab=tokens");
  });

  it("stays query-free for an issue", () => {
    const { navigation } = adapter({ view: "issue", issueId: "M-1", query: "tab=activity" });
    expect(navigation.pathname).toBe("/moct/issues/M-1");
  });
});

describe("same-tab navigation", () => {
  it("applies a query change in place and tells the host", () => {
    const { navigation, setRoute, route } = adapter({ view: "page", path: "settings" });
    navigation.push("/moct/settings?tab=members");
    expect(route()).toEqual({ view: "page", path: "settings", query: "tab=members" });
    expect(post).toHaveBeenCalledWith({
      kind: "route-change",
      route: { view: "page", path: "settings", query: "tab=members" },
    });

    // The second click builds its path from the now-query-free pathname.
    post.mockClear();
    navigation.push(`${navigation.pathname}?tab=tokens`);
    expect(route()).toEqual({ view: "page", path: "settings", query: "tab=tokens" });
    expect(String(post.mock.calls[0]?.[0].route.query)).not.toContain("?");
    expect(setRoute).toHaveBeenCalledTimes(2);
  });

  it("keeps a same-path page in this tab", () => {
    const { navigation, setRoute } = adapter({ view: "board" });
    navigation.push("/moct/issues?view=saved");
    expect(setRoute).toHaveBeenCalledWith({ view: "board", query: "view=saved" });
    expect(post).toHaveBeenCalledWith({
      kind: "route-change",
      route: { view: "board", query: "view=saved" },
    });
  });
});

describe("cross-tab navigation", () => {
  it("opens another page as its own tab instead of mounting it here", () => {
    const { navigation, setRoute } = adapter({ view: "page", path: "projects" });
    navigation.push("/moct/agents");
    expect(setRoute).not.toHaveBeenCalled();
    expect(post).toHaveBeenCalledWith({
      kind: "open-panel",
      route: { view: "page", path: "agents" },
      activate: true,
      replace: false,
    });
  });

  it("opens an issue as its own tab from the board", () => {
    const { navigation } = adapter({ view: "board" });
    navigation.push("/moct/issues/M-1");
    expect(post).toHaveBeenCalledWith({
      kind: "open-panel",
      route: { view: "issue", issueId: "M-1" },
      activate: true,
      replace: false,
    });
  });

  it("hands its own tab over on replace", () => {
    const { navigation } = adapter({ view: "page", path: "settings" });
    navigation.replace("/moct/docs");
    expect(post).toHaveBeenCalledWith({
      kind: "open-panel",
      route: { view: "page", path: "docs" },
      activate: true,
      replace: true,
    });
  });

  it("opens a requested new tab", () => {
    const { navigation } = adapter({ view: "board" });
    navigation.openInNewTab?.("/moct/projects", undefined, { activate: false });
    expect(post).toHaveBeenCalledWith({
      kind: "open-panel",
      route: { view: "page", path: "projects" },
      activate: false,
      beside: true,
    });
  });
});
