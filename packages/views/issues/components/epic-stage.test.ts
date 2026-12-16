// @vitest-environment node
import { describe, expect, it } from "vitest";
import type { Issue } from "@multica/core/types";
import { epicStageSummary, groupSubIssuesByStage } from "./epic-stage";

function child(id: string, status: string, stage: number | null): Issue {
  return {
    id,
    identifier: id.toUpperCase(),
    title: id,
    status: status as Issue["status"],
    parent_issue_id: "parent-1",
    stage,
  } as unknown as Issue;
}

describe("groupSubIssuesByStage", () => {
  it("orders staged groups ascending with unstaged last", () => {
    const groups = groupSubIssuesByStage([
      child("c1", "todo", null),
      child("c2", "todo", 2),
      child("c3", "todo", 1),
    ]);
    expect(groups.map((g) => g.stage)).toEqual([1, 2, null]);
  });
});

describe("epicStageSummary", () => {
  it("returns null when children are not staged", () => {
    expect(
      epicStageSummary([child("a", "done", null), child("b", "todo", null)]),
    ).toBeNull();
  });

  it("summarises per-stage done/total", () => {
    expect(
      epicStageSummary([
        child("a", "done", 1),
        child("b", "done", 1),
        child("c", "todo", 2),
        child("d", "done", 2),
        child("e", "todo", 2),
      ]),
    ).toBe("S1 2/2 · S2 1/3");
  });

  it("labels unstaged leftovers with –", () => {
    expect(
      epicStageSummary([child("a", "done", 1), child("b", "todo", null)]),
    ).toBe("S1 1/1 · – 0/1");
  });
});
