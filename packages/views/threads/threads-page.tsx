"use client";

import { useQuery } from "@tanstack/react-query";
import { threadResolveOptions } from "@multica/core/threads";
import { useWorkspaceId } from "@multica/core/hooks";
import { projectListOptions } from "@multica/core/projects/queries";
import { Button } from "@multica/ui/components/ui/button";
import { Loader2, MessagesSquare } from "@multica/ui/icons";
import { useNavigation } from "../navigation";
import { useT } from "../i18n";
import { IssueDetail } from "../issues/components";
import { parseCommentHighlightHash } from "../issues/components/issue-detail-route";
import { ThreadsHeader } from "./threads-header";

/**
 * The Threads destination (M-1062, Phase 4A): one conversation per scope —
 * the whole workspace or a single project — backed by a hidden issue and
 * rendered through the shared IssueDetail (`variant="thread"`), so pinned
 * comments, the timeline, the composer and trigger chips are all reused.
 *
 * The scope rides the `?project=<id>` query param (absent = Workspace), so
 * a thread link is shareable. A failed resolve is never rendered as an
 * empty thread: it says so and offers a retry.
 */
export function ThreadsPage() {
  const { t } = useT("moct");
  const navigation = useNavigation();
  const wsId = useWorkspaceId();
  const projectId = navigation.searchParams.get("project");

  const { data: projects = [] } = useQuery({
    ...projectListOptions(wsId),
    enabled: Boolean(wsId),
  });
  const {
    data: thread,
    isError,
    isLoading,
    refetch,
  } = useQuery({
    ...threadResolveOptions(wsId, projectId),
    enabled: Boolean(wsId),
  });

  const selectProject = (next: string | null) => {
    const params = new URLSearchParams(navigation.searchParams);
    if (next) params.set("project", next);
    else params.delete("project");
    const query = params.toString();
    navigation.push(
      `${navigation.pathname}${query === "" ? "" : `?${query}`}${navigation.hash}`,
    );
  };

  return (
    <div className="flex min-h-0 flex-1 flex-col">
      {/* Once the thread resolves, the title lives in the ThreadsHeader inside
          the IssueDetail header bar (one bar, not two); this bar only covers
          the loading and error states. */}
      {!thread && (
        <header className="flex h-12 shrink-0 items-center gap-2 border-b px-4">
          <MessagesSquare aria-hidden="true" className="size-4 shrink-0 text-muted-foreground" />
          <h1 className="truncate text-body font-medium">{t(($) => $.threads.page.title)}</h1>
        </header>
      )}
      {isLoading && (
        <div className="flex flex-1 items-center justify-center gap-2 text-body text-muted-foreground">
          <Loader2 aria-hidden="true" className="size-4 animate-spin motion-reduce:animate-none" />
          {t(($) => $.threads.page.loading)}
        </div>
      )}
      {isError && (
        <div className="flex flex-1 flex-col items-center justify-center gap-2 px-4 text-center">
          <p className="text-body font-medium">{t(($) => $.threads.page.error_title)}</p>
          <p className="max-w-sm text-body text-muted-foreground">
            {t(($) => $.threads.page.error_hint)}
          </p>
          <Button type="button" variant="outline" size="sm" onClick={() => void refetch()}>
            {t(($) => $.threads.page.retry)}
          </Button>
        </div>
      )}
      {thread && (
        <IssueDetail
          // One mount per thread, so each scope lands on its own read position.
          key={thread.issue_id}
          issueId={thread.issue_id}
          variant="thread"
          highlightCommentId={parseCommentHighlightHash(navigation.hash)}
          threadHeader={
            <ThreadsHeader
              projects={projects}
              projectId={projectId}
              onSelectProject={selectProject}
              thread={thread}
            />
          }
        />
      )}
    </div>
  );
}
