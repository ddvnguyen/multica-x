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

  it("defaults the row select box to shown and toggles it (M-1000)", () => {
    expect(store.getState().listShowSelectBox).toBe(true);
    store.getState().toggleListShowSelectBox();
    expect(store.getState().listShowSelectBox).toBe(false);
    store.getState().toggleListShowSelectBox();
    expect(store.getState().listShowSelectBox).toBe(true);
  });

  it("restores the select-box preference and keeps the column on old snapshots (M-1000)", () => {
    expect(
      mergeViewStatePersisted({ listShowSelectBox: false }, store.getState()).listShowSelectBox,
    ).toBe(false);
    // A snapshot saved before M-1000 has no field: the column stays shown.
    expect(mergeViewStatePersisted({}, store.getState()).listShowSelectBox).toBe(true);
    // A non-boolean persisted value is not "true", so it reads as hidden only
    // when explicitly false; anything else coerces through the === true check.
    expect(
      mergeViewStatePersisted({ listShowSelectBox: "yes" }, store.getState()).listShowSelectBox,
    ).toBe(false);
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
