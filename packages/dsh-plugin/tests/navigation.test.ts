// @vitest-environment node
import { describe, expect, it, vi } from "vitest";
import {
  BOARD_ROUTE,
  createIslandNavigation,
  FAMILY_ROOTS,
  HIDDEN_AREAS,
  islandParent,
  islandPath,
  islandPathname,
  islandRouteKey,
  parseIslandRoute,
} from "../src/client/navigation";
import { createIslandStorage } from "../src/client/storage";
import { createTabsStore } from "../src/client/tabs";

describe("parseIslandRoute", () => {
  it("reads the board", () => {
    expect(parseIslandRoute("/demo/issues")).toEqual(BOARD_ROUTE);
  });

  it("reads one issue, including an identifier segment", () => {
    expect(parseIslandRoute("/demo/issues/MUL-12")).toEqual({
      view: "issue",
      issueId: "MUL-12",
    });
    expect(parseIslandRoute("/demo/issues/MUL-12#comment-abc")).toEqual({
      view: "issue",
      issueId: "MUL-12",
      hash: "comment-abc",
    });
    expect(parseIslandRoute("/demo/issues/MUL%2D12")).toEqual({
      view: "issue",
      issueId: "MUL-12",
    });
  });

  it("reads the header families and their depth (M-846 B2)", () => {
    expect(parseIslandRoute("/demo/docs")).toEqual({ view: "docs" });
    expect(parseIslandRoute("/demo/docs/d1")).toEqual({
      view: "doc",
      docId: "d1",
    });
    expect(parseIslandRoute("/demo/docs/d1/history")).toEqual({
      view: "doc-history",
      docId: "d1",
    });
    expect(parseIslandRoute("/demo/docs/folders/f1")).toEqual({
      view: "doc-folder",
      folderId: "f1",
    });
    expect(parseIslandRoute("/demo/autopilots")).toEqual({ view: "autopilots" });
    expect(parseIslandRoute("/demo/autopilots/a1")).toEqual({
      view: "autopilot",
      autopilotId: "a1",
    });
    // The extra segments are not pages this panel renders.
    expect(parseIslandRoute("/demo/docs/folders/f1/deeper")).toBeNull();
    expect(parseIslandRoute("/demo/docs/d1/history/2")).toBeNull();
  });

  it("round-trips the header families through their paths", () => {
    const routes = [
      { view: "docs" },
      { view: "doc", docId: "d 1" },
      { view: "doc-history", docId: "d1" },
      { view: "doc-folder", folderId: "f1" },
      { view: "autopilots" },
      { view: "autopilot", autopilotId: "a1" },
    ] as const;

    for (const route of routes) {
      expect(parseIslandRoute(islandPathname("demo", route))).toEqual(route);
    }
    expect(islandParent({ view: "doc", docId: "d1" })).toEqual(FAMILY_ROOTS.docs);
    expect(islandParent({ view: "autopilot", autopilotId: "a1" })).toEqual(
      FAMILY_ROOTS.autopilots,
    );
  });

  it("no longer hides autopilots, which the header opens", () => {
    expect(HIDDEN_AREAS).not.toContain("autopilots");
  });

  it("reads the other six entries of the menu", () => {
    expect(parseIslandRoute("/demo/agents")).toEqual({ view: "agents" });
    expect(parseIslandRoute("/demo/skills")).toEqual({ view: "skills" });
    expect(parseIslandRoute("/demo/inbox")).toEqual({ view: "inbox" });
    expect(parseIslandRoute("/demo/decisions?state=answered&decision=question%3A1")).toEqual({
      view: "decisions",
      query: "state=answered&decision=question%3A1",
    });
    expect(parseIslandRoute("/demo/chat")).toEqual({ view: "chat" });
    expect(parseIslandRoute("/demo/settings")).toEqual({ view: "settings" });
    // Settings addresses its page through the query, never a segment.
    expect(parseIslandRoute("/demo/settings?tab=moct-memory")).toEqual({
      view: "settings",
      query: "tab=moct-memory",
    });
    expect(parseIslandRoute("/demo/settings/billing")).toBeNull();
  });

  it("reads the detail depth of the families that have one", () => {
    expect(parseIslandRoute("/demo/agents/agent-7")).toEqual({
      view: "agent",
      agentId: "agent-7",
    });
    expect(parseIslandRoute("/demo/skills/skill-3")).toEqual({
      view: "skill",
      skillId: "skill-3",
    });
  });

  it("reads a project row's link from the Work panel (M-1165)", () => {
    // The sidebar project rows push `/<slug>/projects/<id>`. Refusing that path
    // made the click do nothing; the island opens it as the project's issues.
    expect(parseIslandRoute("/demo/projects/project-1")).toEqual({
      view: "project",
      projectId: "project-1",
    });
    expect(parseIslandRoute("/demo/projects/project-1?tab=issues")).toEqual({
      view: "project",
      projectId: "project-1",
      query: "tab=issues",
    });
    expect(parseIslandRoute("/demo/projects/project%20one")).toEqual({
      view: "project",
      projectId: "project one",
    });
    expect(parseIslandRoute("/demo/projects")).toBeNull();
    expect(parseIslandRoute("/demo/projects/project-1/extra")).toBeNull();
  });

  it("reads the tier-config page the Team panel links (M-661)", () => {
    // `/agents/tiers` serves TierConfigPage in the web app; the panel must
    // render it instead of an agent detail with id "tiers".
    expect(parseIslandRoute("/demo/agents/tiers")).toEqual({ view: "tier-config" });
    expect(islandPathname("demo", { view: "tier-config" })).toBe("/demo/agents/tiers");
    expect(islandParent({ view: "tier-config" })).toEqual(FAMILY_ROOTS.agents);
    expect(islandRouteKey({ view: "tier-config" })).toBe("tier-config");
  });

  it("reads the runtime detail depth the Runtimes rows push (M-349)", () => {
    // The shared Runtimes page pushes workspace paths, not the settings
    // query the device tab itself lives at; without these the island refuses
    // the click and the row does nothing.
    expect(parseIslandRoute("/demo/runtimes")).toEqual({
      view: "settings",
      query: "tab=runtimes",
    });
    expect(parseIslandRoute("/demo/runtimes/ddv-server")).toEqual({
      view: "runtime",
      machineId: "ddv-server",
    });
    expect(parseIslandRoute("/demo/runtimes/qoder")).toEqual({
      view: "runtime",
      machineId: "qoder",
    });
    expect(parseIslandRoute("/demo/runtimes/machine-1/runtime/rt-2")).toEqual({
      view: "runtime-settings",
      machineId: "machine-1",
      runtimeId: "rt-2",
    });
    expect(parseIslandRoute("/demo/runtimes/machine-1/extra")).toBeNull();
    expect(parseIslandRoute("/demo/runtimes/machine-1/runtime")).toBeNull();
  });

  it("keeps the query the pages address their state with", () => {
    expect(parseIslandRoute("/demo/chat?session=abc")).toEqual({
      view: "chat",
      query: "session=abc",
    });
    expect(parseIslandRoute("/demo/inbox?view=archived&issue=MUL-1")).toEqual({
      view: "inbox",
      query: "view=archived&issue=MUL-1",
    });
  });

  it("reads the Threads destination (S4 / M-1062) with its project scope and comment hash", () => {
    expect(parseIslandRoute("/demo/threads")).toEqual({ view: "threads" });
    expect(parseIslandRoute("/demo/threads?project=project-1")).toEqual({
      view: "threads",
      query: "project=project-1",
    });
    expect(
      parseIslandRoute("/demo/threads?project=project-1#comment-c1"),
    ).toEqual({
      view: "threads",
      query: "project=project-1",
      hash: "comment-c1",
    });
    // Deeper segments are not pages this panel renders.
    expect(parseIslandRoute("/demo/threads/extra")).toBeNull();
  });

  it("refuses every other destination", () => {
    expect(parseIslandRoute("/demo/billing")).toBeNull();
    expect(parseIslandRoute("/demo/issues/MUL-1/extra")).toBeNull();
    // The agent creation flow is not a page this panel renders.
    expect(parseIslandRoute("/demo/agents/new")).toBeNull();
    expect(parseIslandRoute("/demo/inbox/MUL-1")).toBeNull();
  });
});

describe("islandPath", () => {
  it("round-trips every route through the parser", () => {
    const routes = [
      BOARD_ROUTE,
      { view: "issue" as const, issueId: "MUL-9" },
      { view: "project" as const, projectId: "project-1" },
      { view: "agents" as const },
      { view: "agent" as const, agentId: "agent-7" },
      { view: "skills" as const },
      { view: "skill" as const, skillId: "skill-3" },
      { view: "inbox" as const },
      { view: "decisions" as const },
      { view: "chat" as const, query: "session=abc" },
      { view: "inbox" as const, query: "view=archived" },
      { view: "runtime" as const, machineId: "ddv-server" },
      {
        view: "runtime-settings" as const,
        machineId: "machine-1",
        runtimeId: "rt-2",
      },
      { view: "settings" as const },
      { view: "settings" as const, query: "tab=moct-connection" },
    ];
    for (const route of routes) {
      expect(parseIslandRoute(islandPath("demo", route))).toEqual(route);
      // The pathname is the same path without the query, which is what the
      // fork's pages compare against.
      expect(islandPathname("demo", route)).toBe(islandPath("demo", route).split("?")[0]);
    }
  });

  it("names each family after the web app's own route", () => {
    expect(islandPathname("demo", FAMILY_ROOTS.issues)).toBe("/demo/issues");
    expect(islandPathname("demo", FAMILY_ROOTS.agents)).toBe("/demo/agents");
    expect(islandPathname("demo", FAMILY_ROOTS.skills)).toBe("/demo/skills");
    expect(islandPathname("demo", FAMILY_ROOTS.inbox)).toBe("/demo/inbox");
    expect(islandPathname("demo", FAMILY_ROOTS.threads)).toBe("/demo/threads");
    expect(islandPathname("demo", FAMILY_ROOTS.decisions)).toBe("/demo/decisions");
    expect(islandPathname("demo", FAMILY_ROOTS.chat)).toBe("/demo/chat");
    expect(islandPathname("demo", FAMILY_ROOTS.settings)).toBe("/demo/settings");
  });

  it("round-trips the Threads route with query and hash", () => {
    const route = {
      view: "threads" as const,
      query: "project=project-1",
      hash: "comment-c1",
    };
    expect(islandPath("demo", route)).toBe(
      "/demo/threads?project=project-1#comment-c1",
    );
    expect(parseIslandRoute(islandPath("demo", route))).toEqual(route);
    expect(islandPathname("demo", route)).toBe("/demo/threads");
    expect(islandParent({ view: "threads" })).toBeNull();
  });

  it("renders a project route at the Work panel's own path", () => {
    expect(islandPathname("demo", { view: "project", projectId: "project-1" })).toBe(
      "/demo/projects/project-1",
    );
  });

  it("renders runtime detail at the web app's own paths", () => {
    expect(
      islandPathname("demo", { view: "runtime", machineId: "ddv-server" }),
    ).toBe("/demo/runtimes/ddv-server");
    expect(
      islandPathname(
        "demo",
        { view: "runtime-settings", machineId: "m", runtimeId: "r" },
      ),
    ).toBe("/demo/runtimes/m/runtime/r");
  });
});

describe("islandParent", () => {
  it("gives each detail view its family root and each root nothing", () => {
    expect(islandParent({ view: "issue", issueId: "MUL-1" })).toEqual(BOARD_ROUTE);
    expect(islandParent({ view: "project", projectId: "p1" })).toEqual(BOARD_ROUTE);
    expect(islandParent({ view: "agent", agentId: "a" })).toEqual(FAMILY_ROOTS.agents);
    expect(islandParent({ view: "skill", skillId: "s" })).toEqual(FAMILY_ROOTS.skills);
    // Runtime detail returns to the Runtimes settings tab, not a rail root.
    expect(islandParent({ view: "runtime", machineId: "m" })).toEqual({
      view: "settings",
      query: "tab=runtimes",
    });
    expect(
      islandParent({ view: "runtime-settings", machineId: "m", runtimeId: "r" }),
    ).toEqual({ view: "settings", query: "tab=runtimes" });
    for (const root of Object.values(FAMILY_ROOTS)) {
      expect(islandParent(root)).toBeNull();
    }
  });
});

describe("islandRouteKey", () => {
  it("separates the rendered places", () => {
    expect(
      new Set([
        islandRouteKey(BOARD_ROUTE),
        islandRouteKey({ view: "issue", issueId: "MUL-1" }),
        islandRouteKey({ view: "project", projectId: "p1" }),
        islandRouteKey(FAMILY_ROOTS.agents),
        islandRouteKey({ view: "agent", agentId: "a" }),
        islandRouteKey(FAMILY_ROOTS.skills),
        islandRouteKey({ view: "skill", skillId: "s" }),
        islandRouteKey(FAMILY_ROOTS.inbox),
        islandRouteKey(FAMILY_ROOTS.chat),
        islandRouteKey(FAMILY_ROOTS.settings),
        islandRouteKey({ view: "runtime", machineId: "m" }),
        islandRouteKey({
          view: "runtime-settings",
          machineId: "m",
          runtimeId: "r",
        }),
      ]).size,
    ).toBe(12);
  });
});

describe("createIslandNavigation", () => {
  it("swaps the rendered page on push instead of leaving the panel", () => {
    const onChange = vi.fn();
    const navigation = createIslandNavigation({
      slug: "demo",
      route: BOARD_ROUTE,
      onChange,
    });
    navigation.push("/demo/issues/MUL-3");
    expect(onChange).toHaveBeenCalledWith({ view: "issue", issueId: "MUL-3" });
    navigation.push("/demo/projects/project-1");
    expect(onChange).toHaveBeenCalledWith({ view: "project", projectId: "project-1" });
    navigation.push("/demo/chat?session=abc");
    expect(onChange).toHaveBeenCalledWith({ view: "chat", query: "session=abc" });
  });

  it("refuses the surfaces this panel hides (Q8)", () => {
    const onChange = vi.fn();
    const onRefused = vi.fn();
    const navigation = createIslandNavigation({
      slug: "demo",
      route: BOARD_ROUTE,
      onChange,
      onRefused,
    });
    for (const area of HIDDEN_AREAS) {
      navigation.push(`/demo/${area}`);
    }
    expect(onChange).not.toHaveBeenCalled();
    expect(onRefused).toHaveBeenCalledTimes(HIDDEN_AREAS.length);
  });

  it("reports the live hash so comment deep links stay intact (S4 / M-1062)", () => {
    const store = createTabsStore(createIslandStorage(), "demo");
    store.getState().openTab("/demo/threads?project=project-1#comment-c1");
    const navigation = createIslandNavigation({ slug: "demo", tabs: store });
    expect(navigation.pathname).toBe("/demo/threads");
    expect(navigation.searchParams.get("project")).toBe("project-1");
    expect(navigation.hash).toBe("#comment-c1");

    navigation.push("/demo/threads#comment-c2");
    expect(navigation.hash).toBe("#comment-c2");
    navigation.push("/demo/threads");
    expect(navigation.hash).toBe("");
  });

  it("reports where it is and what is behind it", () => {
    const board = createIslandNavigation({
      slug: "demo",
      route: BOARD_ROUTE,
      onChange: vi.fn(),
    });
    expect(board.pathname).toBe("/demo/issues");
    expect(board.canGoBack?.()).toBe(false);

    const issue = createIslandNavigation({
      slug: "demo",
      route: { view: "issue", issueId: "MUL-1" },
      onChange: vi.fn(),
    });
    expect(issue.pathname).toBe("/demo/issues/MUL-1");
    expect(issue.canGoBack?.()).toBe(true);
    expect(issue.getShareableUrl("/demo/issues/MUL-1")).toBe("");
  });

  it("hands the pages the query they address their state with", () => {
    const onChange = vi.fn();
    const chat = createIslandNavigation({
      slug: "demo",
      route: { view: "chat", query: "session=abc" },
      onChange,
    });
    // ChatPage compares its own path against the workspace's chat route, so the
    // pathname must not carry the query.
    expect(chat.pathname).toBe("/demo/chat");
    expect(chat.searchParams.get("session")).toBe("abc");
    chat.back();
    expect(onChange).not.toHaveBeenCalled();
  });
});

describe("createIslandNavigation over the window's history (M-197)", () => {
  function tabs() {
    const values = new Map<string, string>();
    const backing = {
      getItem: (key: string) => values.get(key) ?? null,
      setItem: (key: string, value: string) => values.set(key, value),
      removeItem: (key: string) => values.delete(key),
      key: (index: number) => [...values.keys()][index] ?? null,
      get length() {
        return values.size;
      },
    };
    return createTabsStore(createIslandStorage(backing as any), "demo");
  }

  it("restores Decisions selection through the window's Back and Forward history", () => {
    const store = createTabsStore(createIslandStorage(), "demo");
    store.getState().railEntry(FAMILY_ROOTS.decisions);
    const navigation = createIslandNavigation({ slug: "demo", tabs: store });

    navigation.push("/demo/decisions?state=answered&decision=question%3Acard-9");
    expect(store.getState().activeTab()?.url).toBe(
      "/demo/decisions?state=answered&decision=question%3Acard-9",
    );
    navigation.back();
    expect(store.getState().activeTab()?.url).toBe("/demo/decisions");
    navigation.forward?.();
    expect(store.getState().activeTab()?.url).toBe(
      "/demo/decisions?state=answered&decision=question%3Acard-9",
    );
  });

  it("reads the active tab's pathname and query after tab changes", () => {
    const store = tabs();
    const navigation = createIslandNavigation({ slug: "demo", tabs: store });

    store.getState().openTab("/demo/agents/agent-7");
    expect(navigation.pathname).toBe("/demo/agents/agent-7");
    expect(navigation.searchParams.get("view")).toBeNull();

    navigation.replace(`${navigation.pathname}?view=general`);
    expect(store.getState().activeUrl()).toBe("/demo/agents/agent-7?view=general");
    expect(navigation.pathname).toBe("/demo/agents/agent-7");
    expect(navigation.searchParams.get("view")).toBe("general");
  });

  it("focuses an existing resource tab when a page pushes that resource", () => {
    const store = tabs();
    const boardTab = store.getState().openTab("/demo/issues");
    const issueTab = store.getState().openTab("/demo/issues/MUL-7", {
      activate: false,
    });
    const navigation = createIslandNavigation({ slug: "demo", tabs: store });

    navigation.push("/demo/issues/MUL-7?view=general");

    expect(store.getState().activeId).toBe(issueTab);
    expect(store.getState().activeUrl()).toBe(
      "/demo/issues/MUL-7?view=general",
    );
    expect(store.getState().tabs).toHaveLength(2);
    expect(boardTab).not.toBe(issueTab);
  });

  it("back crosses tabs and forward returns to the tab it left", () => {
    const store = tabs();
    const onChange = vi.fn();
    const navigation = createIslandNavigation({ slug: "demo", tabs: store, onChange });
    store.getState().openTab("/demo/issues");
    store.getState().push("/demo/issues/MUL-1");
    const agents = store.getState().openTab("/demo/agents");

    navigation.back();
    expect(store.getState().activeTab()?.url).toBe("/demo/issues/MUL-1");
    expect(onChange).toHaveBeenLastCalledWith({ view: "issue", issueId: "MUL-1" });

    navigation.forward?.();
    expect(store.getState().activeId).toBe(agents);
    expect(onChange).toHaveBeenLastCalledWith({ view: "agents" });
  });

  it("reports Back as available while the window has somewhere behind it", () => {
    const store = tabs();
    const navigation = createIslandNavigation({ slug: "demo", tabs: store, onChange: vi.fn() });
    store.getState().openTab("/demo/issues");
    expect(navigation.canGoBack?.()).toBe(false);
    store.getState().push("/demo/issues/MUL-2");
    expect(navigation.canGoBack?.()).toBe(true);
  });
});
