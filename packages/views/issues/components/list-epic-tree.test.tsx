// @vitest-environment jsdom
import { describe, expect, it } from "vitest";
import type { Issue } from "@multica/core/types";
import { groupEpicRoots } from "./list-epic-tree";
import type { ChildProgress } from "./list-row";

function issue(id: string, parent: string | null = null): Issue {
  return {
    id,
    identifier: id.toUpperCase(),
    title: id,
    status: "todo",
    parent_issue_id: parent,
    stage: null,
  } as unknown as Issue;
}

describe("groupEpicRoots (M-903)", () => {
  it("nests children under their loaded parent", () => {
    const { roots, childrenByParent, epicIds } = groupEpicRoots([
      issue("epic-1"),
      issue("child-1", "epic-1"),
      issue("child-2", "epic-1"),
      issue("solo-1"),
    ]);
    expect(roots.map((r) => r.id).sort()).toEqual(["epic-1", "solo-1"]);
    expect(childrenByParent.get("epic-1")?.map((c) => c.id).sort()).toEqual([
      "child-1",
      "child-2",
    ]);
    expect(epicIds.has("epic-1")).toBe(true);
    expect(epicIds.has("solo-1")).toBe(false);
  });

  it("keeps orphans whose parent is not loaded as roots", () => {
    const { roots } = groupEpicRoots([issue("orphan-1", "missing-parent")]);
    expect(roots.map((r) => r.id)).toEqual(["orphan-1"]);
  });

  it("treats childProgress entries as epics even when children are paged out", () => {
    const progress = new Map<string, ChildProgress>([
      ["epic-9", { done: 1, total: 3 }],
    ]);
    const { epicIds } = groupEpicRoots([issue("epic-9")], progress);
    expect(epicIds.has("epic-9")).toBe(true);
  });
});
