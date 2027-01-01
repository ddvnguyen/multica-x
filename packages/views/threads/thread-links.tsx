"use client";

import { createContext, useContext, useEffect, type ReactNode } from "react";
import { useQuery } from "@tanstack/react-query";
import { useFeatureEnabled } from "@multica/core/config";
import { useWorkspaceId } from "@multica/core/hooks";
import { useWorkspacePaths } from "@multica/core/paths";
import { useIsGuest } from "@multica/core/permissions";
import { threadListOptions } from "@multica/core/threads";
import { useNavigation } from "../navigation";

const ThreadLinksContext = createContext({ hosted: false, isGuest: false });

/**
 * Mounted by a host that has a Threads page (MMX-web, MMX-DSH). Without it,
 * links to a thread's backing issue open the issue view as before.
 *
 * Reads `useIsGuest` here (where the auth store and workspace context are
 * initialized) rather than inside `useThreadRedirect`, so unhosted unit tests
 * that render `IssueDetailRoute` without an auth store never throw.
 */
export function ThreadLinksProvider({ children }: { children: ReactNode }) {
  const wsId = useWorkspaceId();
  const isGuest = useIsGuest(wsId);
  return (
    <ThreadLinksContext.Provider value={{ hosted: true, isGuest }}>
      {children}
    </ThreadLinksContext.Provider>
  );
}

/**
 * Sends a surface that was about to show a thread's backing issue (an Inbox
 * notification, an `/issues/<key>` link) to the Threads page, on the same
 * comment. Returns true while that redirect is under way, so the caller can
 * skip rendering the issue view.
 */
export function useThreadRedirect(issueId: string | null | undefined, commentId?: string): boolean {
  const { hosted, isGuest } = useContext(ThreadLinksContext);
  const enabled = useFeatureEnabled("mmx_threads");
  const wsId = useWorkspaceId();
  const paths = useWorkspacePaths();
  const navigation = useNavigation();
  // GET /api/workspaces/:id/mmx/threads is member-only (403 for guests).
  const active = hosted && enabled && !isGuest && Boolean(issueId);
  const { data: threads } = useQuery({
    ...threadListOptions(wsId),
    enabled: active && Boolean(wsId),
  });
  const thread = active ? threads?.find((t) => t.issue_id === issueId) : undefined;
  const href = thread
    ? `${paths.threads()}${thread.project_id ? `?project=${encodeURIComponent(thread.project_id)}` : ""}${
        commentId ? `#comment-${commentId}` : ""
      }`
    : null;

  // The navigation adapter is rebuilt on render; `href` alone decides when to go.
  const { replace } = navigation;
  useEffect(() => {
    if (href) replace(href);
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [href]);

  return href !== null;
}
