// @vitest-environment node
import { beforeEach, describe, expect, it } from "vitest";
import { createStore, type StoreApi } from "zustand/vanilla";
import {
  mergeViewStatePersisted,
  viewStoreSlice,
  type IssueViewState,
} from "./view-store";

describe("list view preferences (M-920)", () => {
  let store: StoreApi<IssueViewState>;
  beforeEach(() => {
    store = createStore<IssueViewState>()((set) => viewStoreSlice(set));
  });

  it("offers no grouping as a grouping option", () => {
    store.getState().setGrouping("none");
    expect(store.getState().grouping).toBe("none");
  });

  it("leaves manual sort when grouping is disabled", () => {
    store.getState().setSortBy("position");
    store.getState().setGrouping("none");
    expect(store.getState().sortBy).toBe("updated_at");
    expect(store.getState().sortDirection).toBe("desc");
  });

  it("toggles the related-task tree and its collapsed parents", () => {
    expect(store.getState().listRelatedTasks).toBe(false);
    store.getState().toggleListRelatedTasks();
    expect(store.getState().listRelatedTasks).toBe(true);
    store.getState().toggleListParentCollapsed("p1");
    expect(store.getState().listCollapsedParents).toEqual(["p1"]);
    store.getState().toggleListParentCollapsed("p1");
    expect(store.getState().listCollapsedParents).toEqual([]);
  });

  it("restores the tree preferences from a persisted snapshot", () => {
    const merged = mergeViewStatePersisted(
      { listRelatedTasks: true, listCollapsedParents: ["p1", 3] },
      store.getState(),
    );
    expect(merged.listRelatedTasks).toBe(true);
    // Non-string ids are dropped rather than carried forever.
    expect(merged.listCollapsedParents).toEqual(["p1"]);
  });
});
