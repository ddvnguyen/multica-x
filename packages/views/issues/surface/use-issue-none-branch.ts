"use client";

import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import {
  useQueries,
  useQuery,
  useQueryClient,
  type UseQueryResult,
} from "@tanstack/react-query";
import {
  issueKeys,
  issueTableRowPageOptions,
} from "@multica/core/issues/queries";
import type {
  Issue,
  IssueTableQuerySpec,
  IssueTableRow,
  IssueTableRowsResponse,
} from "@multica/core/types";
import type { IssueStatusPageState } from "./use-issue-status-branches";

/**
 * M-920: "No grouping" is ONE server branch, not one branch per status. The
 * grouped list concatenates status buckets, which can only ever approximate a
 * global sort and pages every bucket at once; a flat list has to sort and page
 * the whole window. `/table/rows` already answers that question with
 * `group: { kind: "none" }` (the export path uses it), so the flat list reads
 * the same keyset-paged contract as Table instead of merging status pages.
 */
const NONE_GROUP = { kind: "none" } as const;

interface NoneCursorState {
  identity: string;
  cursors: Array<string | null>;
}

export type IssueNonePageState = IssueStatusPageState & {
  query?: IssueTableQuerySpec;
  /** Server-hydrated ancestors and matching sub-issues when `include_hierarchy: true`.
   *  `undefined` when hierarchy hydration is off or a settled server response omitted `related_rows`. */
  relatedIssues?: Issue[];
};

export interface IssueNoneBranch {
  enabled: boolean;
  issues: Issue[];
  /** The one page the flat list renders and the footer loads more of. */
  page: IssueNonePageState;
  total: number;
  isTotalKnown: boolean;
  isLoading: boolean;
  isRefreshing: boolean;
}

export function useIssueNoneBranch({
  wsId,
  query,
  includeHierarchy = false,
  enabled,
}: {
  wsId: string;
  query: IssueTableQuerySpec;
  includeHierarchy?: boolean;
  enabled: boolean;
}): IssueNoneBranch {
  const queryClient = useQueryClient();
  const identity = useMemo(
    () =>
      JSON.stringify({
        wsId,
        query,
        group: NONE_GROUP.kind,
        includeHierarchy,
      }),
    [includeHierarchy, query, wsId],
  );
  const [cursorState, setCursorState] = useState<NoneCursorState>(() => ({
    identity,
    cursors: [null],
  }));
  // A new filter/sort identity starts from its head page; the effect below
  // commits the rebase so the stale chain is never queried.
  const state: NoneCursorState = useMemo(
    () =>
      cursorState.identity === identity
        ? cursorState
        : { identity, cursors: [null] as Array<string | null> },
    [cursorState, identity],
  );
  useEffect(() => {
    if (cursorState !== state) setCursorState(state);
  }, [state, cursorState]);

  const pageTargets = useMemo(
    () => (enabled ? state.cursors.map((cursor) => ({ cursor })) : []),
    [enabled, state.cursors],
  );
  const headPlaceholderRef = useRef<IssueTableRowsResponse | null>(null);
  const placeholderWorkspaceRef = useRef(wsId);
  if (placeholderWorkspaceRef.current !== wsId) {
    headPlaceholderRef.current = null;
    placeholderWorkspaceRef.current = wsId;
  }
  const pageQueries = useMemo(
    () =>
      pageTargets.map(({ cursor }) => {
        const placeholder =
          cursor === null ? headPlaceholderRef.current : null;
        return {
          ...issueTableRowPageOptions(wsId, {
            query,
            group: NONE_GROUP,
            group_key: null,
            hierarchy: { enabled: false },
            parent_id: null,
            ...(includeHierarchy ? { include_hierarchy: true } : {}),
            page: { limit: 50, cursor },
          }),
          // Keep the last settled head across a filter/sort transition, the
          // same way the status branches do; tails are detached on purpose.
          ...(placeholder ? { placeholderData: () => placeholder } : {}),
          enabled,
        };
      }),
    [enabled, includeHierarchy, pageTargets, query, wsId],
  );
  const pageResults = useQueries({ queries: pageQueries }) as Array<
    UseQueryResult<IssueTableRowsResponse, Error>
  >;
  useEffect(() => {
    const head = pageTargets[0]?.cursor === null ? pageResults[0] : undefined;
    if (!head?.data || head.isPlaceholderData || head.isError) return;
    headPlaceholderRef.current = head.data;
  }, [pageResults, pageTargets]);

  const headFetching =
    pageTargets.length > 1 &&
    pageTargets[0]?.cursor === null &&
    !!pageResults[0]?.isFetching;

  const data = useMemo(() => {
    const rows: Issue[] = [];
    const seen = new Set<string>();
    const relatedRowItems: IssueTableRow[] = [];
    const seenRelated = new Set<string>();
    let missingServerRelated = false;
    let nextCursor: string | null = null;
    let total = 0;
    let totalKnown = false;
    let isLoading = false;
    let isFetching = false;
    let isError = false;
    for (let index = 0; index < pageTargets.length; index += 1) {
      const target = pageTargets[index];
      const result = pageResults[index];
      if (!target || !result) continue;
      // A broad invalidation makes the loaded tail stale as soon as the head
      // starts refreshing; the effect below drops those cursors.
      if (target.cursor !== null && headFetching) continue;
      const page = result.data;
      if (page) {
        for (const row of page.rows) {
          if (seen.has(row.issue.id)) continue;
          seen.add(row.issue.id);
          rows.push(row.issue);
        }
        if (includeHierarchy) {
          if (page.related_rows !== undefined) {
            for (const row of page.related_rows) {
              if (seenRelated.has(row.issue.id)) continue;
              seenRelated.add(row.issue.id);
              relatedRowItems.push(row);
            }
          } else if (!result.isPlaceholderData) {
            // Settled response from an older backend that does not return
            // related_rows: allow fallback to legacy client-side hydration.
            missingServerRelated = true;
          }
        }
        nextCursor = page.next_cursor;
        if (target.cursor === null) {
          total = page.total;
          totalKnown = true;
        }
      }
      isLoading ||= result.isPending;
      isFetching ||= result.isFetching;
      isError ||= result.isError;
    }
    const relatedRows =
      includeHierarchy && !missingServerRelated ? relatedRowItems : undefined;
    return {
      rows,
      relatedRows,
      nextCursor,
      total,
      totalKnown,
      isLoading,
      isFetching,
      isError,
    };
  }, [headFetching, includeHierarchy, pageResults, pageTargets]);

  const relatedMirrorKey = useMemo(
    () => [...issueKeys.tableAll(wsId), "related-mirror", identity] as const,
    [identity, wsId],
  );
  const relatedSignature = useMemo(
    () =>
      data.relatedRows
        ?.map((row) => `${row.issue.id}:${row.issue.revision}:${row.issue.updated_at}`)
        .join("|") ?? "",
    [data.relatedRows],
  );
  const relatedMirrorQuery = useQuery<{
    rows: IssueTableRow[];
    sourceSignature: string;
  }>({
    queryKey: relatedMirrorKey,
    queryFn: () => ({ rows: [], sourceSignature: "" }),
    enabled: false,
  });
  useEffect(() => {
    if (!enabled || data.relatedRows === undefined) {
      queryClient.removeQueries({ queryKey: relatedMirrorKey, exact: true });
      return;
    }
    queryClient.setQueryData(relatedMirrorKey, {
      rows: data.relatedRows,
      sourceSignature: relatedSignature,
    });
  }, [data.relatedRows, enabled, queryClient, relatedMirrorKey, relatedSignature]);

  const relatedIssues = useMemo(() => {
    if (data.relatedRows === undefined) return undefined;
    const mirrored = relatedMirrorQuery.data;
    const activeRows =
      mirrored && mirrored.sourceSignature === relatedSignature
        ? mirrored.rows
        : data.relatedRows;
    return activeRows.map((row) => row.issue);
  }, [data.relatedRows, relatedMirrorQuery.data, relatedSignature]);

  const headRevisionRef = useRef<{ identity: string; revision: number }>({
    identity,
    revision: 0,
  });
  const headRevision = pageResults[0]?.dataUpdatedAt ?? 0;
  useEffect(() => {
    const previous =
      headRevisionRef.current.identity === identity
        ? headRevisionRef.current.revision
        : 0;
    headRevisionRef.current = { identity, revision: headRevision };
    if (state.cursors.length === 1) return;
    if (!headFetching && previous === headRevision) return;
    // Tail pages belong to the previous snapshot: keep only the head.
    setCursorState((current) =>
      current.identity === identity && current.cursors.length > 1
        ? { ...current, cursors: [null] }
        : current,
    );
  }, [headFetching, headRevision, identity, state.cursors.length]);

  const loadMore = useCallback(() => {
    const cursor = data.nextCursor;
    if (!cursor) return;
    setCursorState((current) => {
      if (current.identity !== identity) return current;
      if (current.cursors.includes(cursor)) return current;
      return { ...current, cursors: [...current.cursors, cursor] };
    });
  }, [data.nextCursor, identity]);

  const retry = useCallback(() => {
    void queryClient.refetchQueries({
      queryKey: issueKeys.tableRows(
        wsId,
        query,
        NONE_GROUP,
        null,
        false,
        null,
        includeHierarchy,
      ),
      exact: false,
      type: "active",
    });
  }, [includeHierarchy, query, queryClient, wsId]);

  const page = useMemo<IssueNoneBranch["page"]>(
    () => ({
      query,
      ...(relatedIssues !== undefined ? { relatedIssues } : {}),
      total: data.totalKnown ? data.total : data.rows.length,
      loaded: data.rows.length,
      hasMore: enabled && !!data.nextCursor,
      isLoading: enabled && data.isLoading,
      isFetching: enabled && data.isFetching,
      isError: enabled && data.isError,
      loadMore,
      retry,
    }),
    [data, enabled, loadMore, query, relatedIssues, retry],
  );

  const headPending = !!pageResults[0]?.isPending && data.rows.length === 0;
  const isRefreshing =
    enabled && !headPending && !!pageResults[0]?.isFetching && data.rows.length > 0;

  return {
    enabled,
    issues: data.rows,
    page,
    total: page.total,
    isTotalKnown: data.totalKnown,
    isLoading: enabled && data.isLoading,
    isRefreshing,
  };
}
