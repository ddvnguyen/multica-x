// @vitest-environment node
import { describe, expect, it } from "vitest";
import { createIslandStorage } from "../src/client/storage";
import { createTabsStore, familyOfUrl } from "../src/client/tabs";

function memoryBacking() {
  const values = new Map<string, string>();
  return {
    getItem: (key: string) => values.get(key) ?? null,
    setItem: (key: string, value: string) => values.set(key, value),
    removeItem: (key: string) => values.delete(key),
    key: (index: number) => [...values.keys()][index] ?? null,
    get length() {
      return values.size;
    },
  };
}

describe("tabs reuse", () => {
  it("reuses the same tab for the same route twice", () => {
    const storage = createIslandStorage(memoryBacking() as any);
    const store = createTabsStore(storage, "demo");
    const first = store.getState().openTab("/demo/issues");
    const second = store.getState().openOrFocus("/demo/issues");
    expect(second).toBe(first);
    expect(store.getState().tabs).toHaveLength(1);
  });

  it("reuses the same tab for the same route with a query", () => {
    const storage = createIslandStorage(memoryBacking() as any);
    const store = createTabsStore(storage, "demo");
    const first = store.getState().openTab("/demo/issues");
    const second = store.getState().openOrFocus("/demo/issues?filter=a");
    expect(second).toBe(first);
    expect(store.getState().tabs).toHaveLength(1);
  });

  it("keeps one main-UI tab and updates it in place across views (M-1035)", () => {
    const storage = createIslandStorage(memoryBacking() as any);
    const store = createTabsStore(storage, "demo");
    const first = store.getState().openOrFocus("/demo/chat?session=a");
    const second = store.getState().openOrFocus("/demo/chat?session=b");
    expect(second).toBe(first);
    expect(store.getState().tabs.map((tab) => tab.url)).toEqual([
      "/demo/chat?session=b",
    ]);
    // Rail/header destinations all share that one main tab.
    store.getState().railEntry({ view: "agents" });
    expect(store.getState().tabs).toHaveLength(1);
    expect(store.getState().tabs[0]?.url).toBe("/demo/agents");
    // Re-opening an issue still gives it its own tab beside the main one.
    store.getState().openOrFocus("/demo/issues/MUL-1");
    expect(store.getState().tabs).toHaveLength(2);
  });

  it("creates separate tabs for two different issues", () => {
    const storage = createIslandStorage(memoryBacking() as any);
    const store = createTabsStore(storage, "demo");
    const first = store.getState().openTab("/demo/issues/MUL-1");
    const second = store.getState().openTab("/demo/issues/MUL-2");
    expect(second).not.toBe(first);
    expect(store.getState().tabs).toHaveLength(2);
  });

  it("dedupes the UUID and identifier spellings of one issue tab (M-1035)", () => {
    const storage = createIslandStorage(memoryBacking() as any);
    const store = createTabsStore(storage, "demo");
    const uuid = "123e4567-e89b-12d3-a456-426614174000";
    const first = store.getState().openTab(`/demo/issues/${uuid}`);
    // The page canonicalises UUID -> MUL-1 in place; it is the same tab.
    store.getState().push("/demo/issues/MUL-1");
    expect(store.getState().tabs).toHaveLength(1);
    expect(store.getState().tabs[0]?.id).toBe(first);
    expect(store.getState().tabs[0]?.url).toBe("/demo/issues/MUL-1");
    // Opening either spelling again focuses the one issue tab.
    expect(store.getState().openOrFocus(`/demo/issues/${uuid}`)).toBe(first);
    expect(store.getState().openOrFocus("/demo/issues/MUL-1")).toBe(first);
    expect(store.getState().tabs).toHaveLength(1);
  });

  it("opens a new issue tab on replace to a different issue (M-1035)", () => {
    const storage = createIslandStorage(memoryBacking() as any);
    const store = createTabsStore(storage, "demo");
    const first = store.getState().openOrFocus("/demo/issues/MUL-1");
    store.getState().replace("/demo/issues/MUL-2");
    expect(store.getState().tabs).toHaveLength(2);
    expect(store.getState().tabs.find((t) => t.id === first)?.url).toBe("/demo/issues/MUL-1");
    expect(store.getState().activeTab()?.url).toBe("/demo/issues/MUL-2");
  });

  it("reuses a pinned tab instead of opening a duplicate", () => {
    const storage = createIslandStorage(memoryBacking() as any);
    const store = createTabsStore(storage, "demo");
    const first = store.getState().openTab("/demo/issues", { pinned: true });
    const second = store.getState().openOrFocus("/demo/issues?x=1");
    expect(second).toBe(first);
    expect(store.getState().tabs[0]?.pinned).toBe(true);
  });

  it("closing the reused tab removes it", () => {
    const storage = createIslandStorage(memoryBacking() as any);
    const store = createTabsStore(storage, "demo");
    const first = store.getState().openTab("/demo/issues");
    store.getState().openOrFocus("/demo/issues?x=1");
    store.getState().closeTab(first);
    expect(store.getState().tabs.find((t) => t.id === first)).toBeUndefined();
  });
});

describe("per-workspace tabs (M-1035)", () => {
  it("keeps each workspace's tab strip under its own key", () => {
    const backing = memoryBacking();
    const storage = createIslandStorage(backing as any);
    const demo = createTabsStore(storage, "demo");
    demo.getState().openTab("/demo/issues/MUL-1");
    const other = createTabsStore(storage, "other");
    other.getState().openTab("/other/issues/MUL-9");

    // Switching workspace never carries one tenant's strip into another.
    expect(other.getState().tabs.map((tab) => tab.url)).toEqual(["/other/issues/MUL-9"]);
    expect(demo.getState().tabs.map((tab) => tab.url)).toEqual(["/demo/issues/MUL-1"]);
    expect(backing.getItem("multica.dsh.tabs.v1.demo")).not.toBeNull();
    expect(backing.getItem("multica.dsh.tabs.v1.other")).not.toBeNull();
  });

  it("keeps issue aliases inside their own workspace store", () => {
    const storage = createIslandStorage(memoryBacking() as any);
    const uuid = "123e4567-e89b-12d3-a456-426614174000";
    const demo = createTabsStore(storage, "demo");
    demo.getState().openTab(`/demo/issues/${uuid}`);
    demo.getState().push("/demo/issues/MUL-1");
    // The same identifier in another workspace is another issue, not demo's.
    const other = createTabsStore(storage, "other");
    other.getState().openTab("/other/issues/MUL-1");
    other.getState().openTab(`/other/issues/${uuid}`);
    expect(other.getState().tabs).toHaveLength(2);
  });

  it("migrates the legacy one-workspace payload onto the first workspace", () => {
    const backing = memoryBacking();
    backing.setItem(
      "multica.dsh.tabs.v1",
      JSON.stringify({
        state: {
          tabs: [{ id: "legacy", url: "/demo/agents", pinned: false, memento: { scroll: {}, view: {} } }],
          activeId: "legacy",
          mru: ["legacy"],
          entries: [{ tabId: "legacy", url: "/demo/agents" }],
          index: 0,
        },
        version: 0,
      }),
    );
    const storage = createIslandStorage(backing as any);
    const store = createTabsStore(storage, "demo");
    expect(store.getState().tabs.map((tab) => tab.url)).toEqual(["/demo/agents"]);
    expect(backing.getItem("multica.dsh.tabs.v1.demo")).not.toBeNull();
    expect(backing.getItem("multica.dsh.tabs.v1")).toBeNull();
  });
});

describe("project routes (M-1165)", () => {
  it("belongs to the issues family and reuses the main tab", () => {
    expect(familyOfUrl("/demo/projects/project-1")).toBe("issues");
    const storage = createIslandStorage(memoryBacking() as any);
    const store = createTabsStore(storage, "demo");
    const first = store.getState().openOrFocus("/demo/issues");
    const second = store.getState().openOrFocus("/demo/projects/project-1");
    expect(second).toBe(first);
    expect(store.getState().tabs.map((tab) => tab.url)).toEqual([
      "/demo/projects/project-1",
    ]);
  });
});
