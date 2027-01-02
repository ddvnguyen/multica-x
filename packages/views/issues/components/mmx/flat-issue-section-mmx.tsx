"use client";

import { useEffect, useMemo } from "react";
import { Virtuoso } from "react-virtuoso";
import { Button } from "@multica/ui/components/ui/button";
import type { Issue, IssueStatus, Project } from "@multica/core/types";
import { ListRow, rowParity, type ChildProgress } from "../list-row";
import { ListLoadMoreFooter } from "../list-load-more-footer";
import { buildFlatRows, buildListTreeRows, type ListTreeRow } from "../list-tree";
import { mergeServerRelatedIssues } from "./flat-hierarchy-mmx";
import { useTreeParents } from "../use-tree-parents";
import { useT } from "../../../i18n";
import type { IssueNonePageState } from "../../surface/use-issue-none-branch";
import { VirtuosoSeed, VIRTUOSO_SEED_COUNT } from "../../../common/virtuoso-seed";

const LIST_ROW_HEIGHT = "var(--issue-row-height)";

/**
 * M-920: the "No grouping" list — every issue in one flat section in the
 * server's global order (the `{ kind: "none" }` branch), optionally as a
 * related-task tree. No status headers, no drag targets; the active sort and
 * filters still decide the rows.
 */
export function FlatIssueSection({
  issues,
  visibleStatuses,
  related,
  collapsedParents,
  onToggleParent,
  childProgressMap,
  projectMap,
  projectId,
  page,
  registerSectionOrder,
  unregisterSectionOrder,
  scrollParent,
  rowHeight,
}: {
  issues: Issue[];
  visibleStatuses: readonly IssueStatus[];
  related: boolean;
  collapsedParents: ReadonlySet<string>;
  onToggleParent: (issueId: string) => void;
  childProgressMap: Map<string, ChildProgress>;
  projectMap?: Map<string, Project>;
  projectId?: string;
  /** The single globally-sorted page backing the flat list. */
  page: IssueNonePageState;
  registerSectionOrder: (key: string, ids: readonly string[]) => void;
  unregisterSectionOrder: (key: string) => void;
  scrollParent: HTMLElement | null;
  rowHeight: number | undefined;
}) {
  const { t } = useT("issues");
  const hasServerHierarchy = page.relatedIssues !== undefined;
  const legacyTreeIssues = useTreeParents(issues, related && !hasServerHierarchy, visibleStatuses, page.query, childProgressMap);
  const treeIssues = useMemo(
    () => (related && hasServerHierarchy ? mergeServerRelatedIssues(issues, page.relatedIssues, visibleStatuses) : legacyTreeIssues),
    [hasServerHierarchy, issues, legacyTreeIssues, page.relatedIssues, related, visibleStatuses],
  );
  const rows = useMemo(
    () => related
      ? buildListTreeRows(treeIssues, collapsedParents)
      : buildFlatRows(issues),
    [issues, treeIssues, related, collapsedParents],
  );
  // M-920: publish the displayed (tree-aware) order so J/K follows the flat
  // list exactly as rendered — including nested sub-issues.
  const flatOrderKey = useMemo(
    () => rows.map((row) => row.issue.id).join(","),
    [rows],
  );
  useEffect(() => {
    registerSectionOrder(
      "flat",
      rows.map((row) => row.issue.id),
    );
    return () => unregisterSectionOrder("flat");
    // eslint-disable-next-line react-hooks/exhaustive-deps -- order key carries the content
  }, [registerSectionOrder, unregisterSectionOrder, flatOrderKey]);
  const loading = page.isLoading || page.isFetching;

  const components = useMemo(
    () => ({
      Footer: () =>
        page.hasMore ? (
          <div className="flex justify-center py-3">
            <Button variant="outline" size="sm" disabled={loading} onClick={page.loadMore}>
              {loading ? t(($) => $.table.loading_branch) : t(($) => $.table.load_more)}
            </Button>
          </div>
        ) : null,
    }),
    // eslint-disable-next-line react-hooks/exhaustive-deps -- page identity covers the footer state
    [page.hasMore, loading, t],
  );

  const computeItemKey = (_index: number, row: ListTreeRow) => row.issue.id;
  const itemContent = (index: number, row: ListTreeRow) => {
    const issue = row.issue;
    const project =
      issue.project_id && issue.project_id !== projectId
        ? projectMap?.get(issue.project_id)
        : undefined;
    return (
      <ListRow
        issue={issue}
        parity={rowParity(index)}
        childProgress={childProgressMap.get(issue.id)}
        project={project}
        indent={row.depth}
        treeToggle={
          row.hasChildren
            ? { expanded: !row.collapsed, onToggle: () => onToggleParent(issue.id) }
            : undefined
        }
      />
    );
  };

  if (rows.length === 0) {
    if (page.isError) {
      return (
        <ListLoadMoreFooter
          hasMore={page.hasMore}
          isLoading={page.isLoading || page.isFetching}
          total={page.total}
          onLoadMore={page.loadMore}
          isError
          onRetry={page.retry}
          errorLabel={t(($) => $.detail.section_load_failed_retry)}
        />
      );
    }
    return (
      <p className="py-6 text-center text-caption text-muted-foreground">
        {t(($) => $.list.empty_status)}
      </p>
    );
  }

  return scrollParent ? (
    <Virtuoso
      customScrollParent={scrollParent}
      data={rows}
      computeItemKey={computeItemKey}
      initialItemCount={Math.min(rows.length, VIRTUOSO_SEED_COUNT)}
      defaultItemHeight={rowHeight}
      increaseViewportBy={{ top: 400, bottom: 400 }}
      components={components}
      itemContent={itemContent}
    />
  ) : (
    <VirtuosoSeed
      data={rows}
      itemContent={itemContent}
      computeItemKey={computeItemKey}
      estimatedItemHeight={LIST_ROW_HEIGHT}
    />
  );
}
