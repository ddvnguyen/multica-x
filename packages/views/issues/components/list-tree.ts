import type { Issue } from "@multica/core/types";

/** One display row in the list view's related-task tree. */
export interface ListTreeRow {
  issue: Issue;
  /** 0 for a top-level row, 1 for a direct sub-issue, and so on. */
  depth: number;
  /** Whether the row has visible children (so it gets a disclosure caret). */
  hasChildren: boolean;
  /** Whether its children are hidden right now. */
  collapsed: boolean;
}

/** Guards against a malformed parent cycle turning the list into an infinite loop. */
const MAX_DEPTH = 8;

/**
 * Order `issues` as a forest: every issue whose parent is not in the list is a
 * root, and each root is immediately followed by its sub-issues, recursively.
 * Input order is preserved at every level, so the active sort still decides
 * which parent and which sibling comes first.
 *
 * A collapsed parent contributes itself but none of its descendants. Issues
 * whose parent sits in the list but is filtered out stay roots — they must not
 * disappear just because their parent was filtered away.
 */
export function buildListTreeRows(
  issues: readonly Issue[],
  collapsed: ReadonlySet<string>,
): ListTreeRow[] {
  const byId = new Map(issues.map((issue) => [issue.id, issue]));
  const childrenOf = new Map<string, Issue[]>();
  const roots: Issue[] = [];
  for (const issue of issues) {
    const parentId = issue.parent_issue_id;
    if (parentId && byId.has(parentId) && parentId !== issue.id) {
      const siblings = childrenOf.get(parentId);
      if (siblings) siblings.push(issue);
      else childrenOf.set(parentId, [issue]);
    } else {
      roots.push(issue);
    }
  }

  const rows: ListTreeRow[] = [];
  const seen = new Set<string>();
  const visit = (issue: Issue, depth: number) => {
    if (seen.has(issue.id) || depth > MAX_DEPTH) return;
    seen.add(issue.id);
    const children = childrenOf.get(issue.id) ?? [];
    const isCollapsed = collapsed.has(issue.id);
    rows.push({
      issue,
      depth,
      hasChildren: children.length > 0,
      collapsed: isCollapsed,
    });
    if (isCollapsed) {
      // Mark the hidden subtree as visited so the unreachable-node fallback
      // below does not resurrect it.
      const hide = (parentId: string) => {
        for (const child of childrenOf.get(parentId) ?? []) {
          if (seen.has(child.id)) continue;
          seen.add(child.id);
          hide(child.id);
        }
      };
      hide(issue.id);
      return;
    }
    for (const child of children) visit(child, depth + 1);
  };
  for (const root of roots) visit(root, 0);
  // A cycle can leave nodes unreachable from any root; show them flat rather
  // than losing them.
  for (const issue of issues) {
    if (!seen.has(issue.id)) visit(issue, 0);
  }
  return rows;
}

/** Flat rows for the normal (non-tree) list. */
export function buildFlatRows(issues: readonly Issue[]): ListTreeRow[] {
  return issues.map((issue) => ({
    issue,
    depth: 0,
    hasChildren: false,
    collapsed: false,
  }));
}

/** Parents that `issues` point at but do not contain, in first-reference order. */
export function missingParentIds(issues: readonly Issue[]): string[] {
  const loaded = new Set(issues.map((issue) => issue.id));
  const missing = new Set<string>();
  for (const issue of issues) {
    const parentId = issue.parent_issue_id;
    if (parentId && !loaded.has(parentId)) missing.add(parentId);
  }
  return [...missing];
}

/**
 * Add each fetched parent just before its first sub-issue, so the tree places
 * the family where that sub-issue sorted.
 */
export function withParents(
  issues: readonly Issue[],
  parents: readonly Issue[],
): Issue[] {
  const loaded = new Set(issues.map((issue) => issue.id));
  const pending = new Map(
    parents.filter((p) => !loaded.has(p.id)).map((p) => [p.id, p]),
  );
  const out: Issue[] = [];
  const add = (issue: Issue) => {
    const parent = pending.get(issue.parent_issue_id ?? "");
    if (parent) {
      pending.delete(parent.id);
      add(parent);
    }
    out.push(issue);
  };
  for (const issue of issues) add(issue);
  return out;
}

/** Parents in `issues` with more sub-issues than `issues` contains. */
export function parentsMissingChildren(
  issues: readonly Issue[],
  childProgress: ReadonlyMap<string, { total: number }>,
): string[] {
  const loaded = new Map<string, number>();
  for (const { parent_issue_id: id } of issues) {
    if (id) loaded.set(id, (loaded.get(id) ?? 0) + 1);
  }
  return issues
    .filter((i) => (childProgress.get(i.id)?.total ?? 0) > (loaded.get(i.id) ?? 0))
    .map((i) => i.id);
}

/** Append the fetched sub-issues `issues` does not already contain. */
export function withChildren(
  issues: Issue[],
  children: readonly Issue[],
): Issue[] {
  const loaded = new Set(issues.map((issue) => issue.id));
  const extra = children.filter((child) => !loaded.has(child.id));
  return extra.length ? [...issues, ...extra] : issues;
}
