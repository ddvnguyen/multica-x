import { describe, expect, it } from "vitest";
import type { Issue } from "@multica/core/types";
import {
  buildFlatRows,
  buildListTreeRows,
  missingParentIds,
  parentsMissingChildren,
  withChildren,
  withParents,
} from "./list-tree";

function issue(id: string, parent: string | null = null): Issue {
  return {
    id,
    parent_issue_id: parent,
    title: id,
    status: "todo",
  } as unknown as Issue;
}

const ids = (rows: { issue: Issue }[]) => rows.map((row) => row.issue.id);

describe("buildListTreeRows", () => {
  it("keeps a flat list when nothing has a parent", () => {
    const rows = buildListTreeRows([issue("a"), issue("b")], new Set());
    expect(ids(rows)).toEqual(["a", "b"]);
    expect(rows.map((row) => row.depth)).toEqual([0, 0]);
  });

  it("nests children directly under their parent and keeps sibling order", () => {
    const rows = buildListTreeRows(
      [issue("a"), issue("b"), issue("a1", "a"), issue("a2", "a")],
      new Set(),
    );
    expect(ids(rows)).toEqual(["a", "a1", "a2", "b"]);
    expect(rows.map((row) => row.depth)).toEqual([0, 1, 1, 0]);
  });

  it("hides a collapsed parent's descendants", () => {
    const rows = buildListTreeRows(
      [issue("a"), issue("a1", "a"), issue("a1x", "a1"), issue("b")],
      new Set(["a"]),
    );
    expect(ids(rows)).toEqual(["a", "b"]);
    expect(rows[0]).toMatchObject({ depth: 0, hasChildren: true, collapsed: true });
  });

  it("keeps a child whose parent is filtered out as a root", () => {
    const rows = buildListTreeRows([issue("orphan", "gone")], new Set());
    expect(ids(rows)).toEqual(["orphan"]);
    expect(rows[0]!.depth).toBe(0);
  });

  it("marks parents so the row can render a disclosure caret", () => {
    const rows = buildListTreeRows([issue("a"), issue("a1", "a")], new Set());
    expect(rows[0]).toMatchObject({ hasChildren: true, collapsed: false });
    expect(rows[1]).toMatchObject({ hasChildren: false });
  });
});

describe("buildFlatRows", () => {
  it("emits every issue at depth zero", () => {
    const rows = buildFlatRows([issue("a"), issue("a1", "a")]);
    expect(ids(rows)).toEqual(["a", "a1"]);
    expect(rows.every((row) => row.depth === 0)).toBe(true);
  });
});

describe("parents that are not on the loaded page", () => {
  it("lists each missing parent once", () => {
    expect(missingParentIds([issue("a1", "a"), issue("a2", "a"), issue("b")])).toEqual(["a"]);
  });

  it("puts a fetched parent before its first sub-issue so the family nests", () => {
    const loaded = [issue("b"), issue("a1", "a"), issue("c"), issue("a2", "a")];
    const rows = buildListTreeRows(withParents(loaded, [issue("a")]), new Set());
    expect(ids(rows)).toEqual(["b", "a", "a1", "a2", "c"]);
    expect(rows.map((row) => row.depth)).toEqual([0, 0, 1, 1, 0]);
  });
});

describe("sub-issues on a later page", () => {
  const loaded = [issue("a"), issue("a1", "a"), issue("b")];

  it("asks only for parents with more sub-issues than are loaded", () => {
    const progress = new Map([["a", { total: 3 }], ["b", { total: 0 }]]);
    expect(parentsMissingChildren(loaded, progress)).toEqual(["a"]);
    expect(parentsMissingChildren(loaded, new Map([["a", { total: 1 }]]))).toEqual([]);
  });

  it("nests fetched sub-issues under their parent without duplicates", () => {
    const merged = withChildren(loaded, [issue("a1", "a"), issue("a2", "a")]);
    expect(ids(buildListTreeRows(merged, new Set()))).toEqual(["a", "a1", "a2", "b"]);
  });
});
