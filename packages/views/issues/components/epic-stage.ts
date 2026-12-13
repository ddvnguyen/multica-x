import { issueBehavesAs } from "@multica/core/issues";
import type { Issue } from "@multica/core/types";

// groupSubIssuesByStage orders a parent's children for display: staged groups
// ascending by stage, then the unstaged group (stage === null) last. Callers
// render a per-group stage header only when the set is actually staged.
export function groupSubIssuesByStage(
  children: Issue[],
): { stage: number | null; items: Issue[] }[] {
  const byStage = new Map<number, Issue[]>();
  const unstaged: Issue[] = [];
  for (const c of children) {
    if (c.stage != null) {
      const arr = byStage.get(c.stage);
      if (arr) arr.push(c);
      else byStage.set(c.stage, [c]);
    } else {
      unstaged.push(c);
    }
  }
  const groups: { stage: number | null; items: Issue[] }[] = [...byStage.keys()]
    .sort((a, b) => a - b)
    .map((s) => ({ stage: s, items: byStage.get(s) as Issue[] }));
  if (unstaged.length > 0) groups.push({ stage: null, items: unstaged });
  return groups;
}

/**
 * Compact per-stage progress summary for the Epic strip in the issue header
 * (M-903 Slice 1D): `S1 2/2 · S2 1/3`, or null when the children are not
 * staged. Numbers only, so no new locale keys are needed.
 */
export function epicStageSummary(children: Issue[]): string | null {
  const groups = groupSubIssuesByStage(children);
  const staged = groups.length > 1 || groups[0]?.stage != null;
  if (!staged) return null;
  return groups
    .map(({ stage: groupStage, items }) => {
      const done = items.filter((child) => issueBehavesAs(child, "done")).length;
      const label = groupStage == null ? "–" : `S${groupStage}`;
      return `${label} ${done}/${items.length}`;
    })
    .join(" · ");
}
