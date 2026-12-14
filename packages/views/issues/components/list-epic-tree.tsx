"use client";

import { memo, useMemo, useState } from "react";
import { ChevronRight } from "@multica/ui/icons";
import type { Issue, Project } from "@multica/core/types";
import { useT } from "../../i18n";
import { ListRow, rowParity, type ChildProgress } from "./list-row";
import { ProgressRing } from "./progress-ring";

export type EpicTreeFilter = "all" | "parents" | "top";

export function groupEpicRoots(
  issues: Issue[],
  childProgressMap?: Map<string, ChildProgress>,
) {
  const byId = new Map(issues.map((i) => [i.id, i]));
  const childrenByParent = new Map<string, Issue[]>();
  for (const issue of issues) {
    if (!issue.parent_issue_id) continue;
    const bucket = childrenByParent.get(issue.parent_issue_id);
    if (bucket) bucket.push(issue);
    else childrenByParent.set(issue.parent_issue_id, [issue]);
  }
  const epicIds = new Set<string>();
  for (const issue of issues) {
    if (childrenByParent.has(issue.id)) epicIds.add(issue.id);
    else if ((childProgressMap?.get(issue.id)?.total ?? 0) > 0) epicIds.add(issue.id);
  }
  const roots = issues.filter(
    (i) => !i.parent_issue_id || !byId.has(i.parent_issue_id),
  );
  return { roots, childrenByParent, epicIds };
}

/**
 * Collapsible Epic → child tree for the list view (M-903 Slice 1D).
 *
 * Built only from the already-loaded flat `issues` plus the shared
 * `childProgressMap`, so it adds no new queries. Children whose parent is
 * not in the loaded set render as top-level rows (their ↳ parent pill still
 * marks them as sub-issues). Drag-and-drop stays in the status groups below;
 * this tree is an overview and renders non-drag rows on purpose.
 */
export const ListEpicTree = memo(function ListEpicTree({
  issues,
  childProgressMap,
  projectMap,
  projectId,
}: {
  issues: Issue[];
  childProgressMap?: Map<string, ChildProgress>;
  projectMap?: Map<string, Project>;
  projectId?: string;
}) {
  const { t } = useT("issues");
  const [open, setOpen] = useState(false);
  const [filter, setFilter] = useState<EpicTreeFilter>("all");
  const [collapsed, setCollapsed] = useState<ReadonlySet<string>>(new Set());

  const { roots, childrenByParent, epicIds } = useMemo(
    () => groupEpicRoots(issues, childProgressMap),
    [issues, childProgressMap],
  );

  const visibleRoots = useMemo(() => {
    if (filter === "parents") return roots.filter((r) => epicIds.has(r.id));
    if (filter === "top") return roots;
    return roots;
  }, [roots, filter, epicIds]);

  if (roots.length === 0) return null;

  const epicCount = [...epicIds].filter((id) => roots.some((r) => r.id === id)).length;
  const toggleCollapsed = (id: string) =>
    setCollapsed((prev) => {
      const next = new Set(prev);
      if (next.has(id)) next.delete(id);
      else next.add(id);
      return next;
    });

  const projectFor = (issue: Issue) =>
    issue.project_id && issue.project_id !== projectId
      ? projectMap?.get(issue.project_id)
      : undefined;

  const filterButton = (value: EpicTreeFilter, label: string) => (
    <button
      key={value}
      type="button"
      onClick={() => setFilter(value)}
      aria-pressed={filter === value}
      className={`px-2 py-0.5 text-micro transition-colors ${
        filter === value
          ? "rounded-md bg-primary/15 font-medium text-foreground"
          : "rounded-md text-muted-foreground hover:text-foreground"
      }`}
    >
      {label}
    </button>
  );

  return (
    <div data-mc="list-epic-tree" className="mb-1 rounded-md border border-border/60 bg-card/30">
      <div className="flex items-center gap-1 px-2 py-1">
        <button
          type="button"
          onClick={() => setOpen((v) => !v)}
          aria-expanded={open}
          title={t(($) => $.table.hierarchy_description)}
          aria-label={t(($) => $.table.hierarchy_description)}
          className="flex items-center gap-1 text-body font-medium text-foreground hover:text-foreground/80 transition-colors"
        >
          <ChevronRight
            className={`h-3.5 w-3.5 text-muted-foreground transition-transform duration-150 motion-reduce:transition-none ${open ? "rotate-90" : ""}`}
          />
          <span className="tabular-nums">
            {epicCount}/{roots.length}
          </span>
        </button>
        <ProgressRing
          done={roots.filter((r) => (childProgressMap?.get(r.id)?.total ?? 0) > 0 &&
            (childProgressMap?.get(r.id)?.done ?? 0) >= (childProgressMap?.get(r.id)?.total ?? 0)).length}
          total={epicCount}
          size={11}
        />
        <div className="ml-auto flex items-center gap-0.5" role="group">
          {filterButton("all", t(($) => $.scope.all_label))}
          {filterButton("parents", t(($) => $.display.group_parent))}
          {filterButton("top", t(($) => $.swimlane.no_parent))}
        </div>
      </div>
      {open && (
        <div className="border-t border-border/60">
          {visibleRoots.map((root, index) => {
            const kids = filter === "top" ? [] : (childrenByParent.get(root.id) ?? []);
            const isCollapsed = collapsed.has(root.id);
            return (
              <div key={root.id}>
                <div className="flex items-center">
                  {kids.length > 0 && (
                    <button
                      type="button"
                      onClick={() => toggleCollapsed(root.id)}
                      aria-expanded={!isCollapsed}
                      aria-label={root.identifier}
                      className="ml-1 inline-flex h-5 w-5 shrink-0 items-center justify-center rounded-sm text-muted-foreground hover:bg-accent hover:text-foreground transition-colors"
                    >
                      <ChevronRight
                        className={`h-3 w-3 transition-transform duration-150 motion-reduce:transition-none ${isCollapsed ? "" : "rotate-90"}`}
                      />
                    </button>
                  )}
                  <div className="min-w-0 flex-1">
                    <ListRow
                      issue={root}
                      parity={rowParity(index)}
                      childProgress={childProgressMap?.get(root.id)}
                      project={projectFor(root)}
                    />
                  </div>
                </div>
                {kids.length > 0 && !isCollapsed && (
                  <div className="ml-6 border-l border-border/60 pl-1">
                    {kids.map((child, childIndex) => (
                      <ListRow
                        key={child.id}
                        issue={child}
                        parity={rowParity(childIndex)}
                        childProgress={childProgressMap?.get(child.id)}
                        project={projectFor(child)}
                      />
                    ))}
                  </div>
                )}
              </div>
            );
          })}
        </div>
      )}
    </div>
  );
});
