"use client";

import { useMemo, useState, useSyncExternalStore } from "react";
import { createPortal } from "react-dom";
import { useQuery } from "@tanstack/react-query";
import {
  AgentSideStack,
  IssueSideStack,
  ProjectSideStack,
  RuntimeSideStack,
  SkillSideStack,
  issueTasksOptions,
  resolveWorkdirCopyTarget,
  runtimeListOptions,
  useCanonicalIssue,
  useWorkspaceId,
} from "../fork";
import {
  REMOTE_WORKTREE_NOTE,
  isOtherDaemonRun,
  openWorktreeInSideTab,
  taskForWorkdir,
  type WorktreeTabKind,
} from "./open-worktree";
import { hostShell } from "./shell-runtime";
import { useSidebarFolder } from "./sidebar-folder";
import {
  getSidePreviewTargets,
  subscribeSidePreview,
} from "./side-preview-store";
import type { SidePreviewTargetRef } from "./side-preview";

/**
 * The island's half of the side preview (M-336, generalized in G6).
 *
 * Every dsh tab body of the preview kind publishes its container here, and the
 * island paints the matching side stack into it. The portal keeps the island's
 * providers — the query client, the workspace pointer, the fork's contexts —
 * around content that lives in another React tree (the shell's), which a second
 * root would not have: the preview is the same composition the detail page's
 * sidebar renders, so it must resolve the same queries and mutations.
 *
 * The id and view a stack needs come from the tab's own navigation params,
 * which can change while the tab stays open (a reveal hands the same tab
 * another target). React keys the portal by container, not by target, so a
 * reveal swaps the content of one pane instead of remounting it.
 */
export function SidePreviewPortals() {
  const targets = useSyncExternalStore(subscribeSidePreview, getSidePreviewTargets, getSidePreviewTargets);
  return (
    <>
      {targets.map((target) =>
        createPortal(
          <div className="flex min-h-0 flex-col" data-multica-side-preview-content="">
            {target.target === null ? (
              <SidePreviewEmpty />
            ) : (
              <SidePreviewContent key={`${target.target.view}:${target.target.id}`} target={target.target} />
            )}
          </div>,
          target.surface,
          target.key,
        ),
      )}
    </>
  );
}

/** Dispatches one preview target to its view-specific side stack. */
function SidePreviewContent({ target }: { target: SidePreviewTargetRef }) {
  if (target.view === "issue") {
    return <SidePreviewIssue issueId={target.id} />;
  }
  if (target.view === "agent") {
    return <AgentSideStack agentId={target.id} />;
  }
  if (target.view === "runtime") {
    return <RuntimeSideStack runtimeId={target.id} />;
  }
  if (target.view === "skill") {
    return <SkillSideStack skillId={target.id} />;
  }
  if (target.view === "project") {
    return <ProjectSideStack projectId={target.id} />;
  }
  return <SidePreviewPending target={target} />;
}

/**
 * One issue preview: the identifier header over the fork's side stack.
 *
 * The tab chip is generic because dsh captures it once at open time and never
 * rewrites it, and one tab serves every target a reveal hands it — the
 * identifier therefore lives here, where it follows the params. The read is the
 * same detail query the side stack resolves, so the header costs no second
 * request.
 */
function SidePreviewIssue({ issueId }: { issueId: string }) {
  return (
    <div className="flex min-h-0 flex-1 flex-col">
      <SidePreviewIssueHeader issueId={issueId} />
      <IssueSideStack issueId={issueId} />
    </div>
  );
}

/** The identifier and title above the stack; nothing renders until the issue reads. */
function SidePreviewIssueHeader({ issueId }: { issueId: string }) {
  const wsId = useWorkspaceId();
  const { issue } = useCanonicalIssue(wsId, issueId, { enabled: wsId !== "" });
  if (issue === undefined) return null;
  // S4: Open worktree, when this host can draw the built-in files/terminal tab.
  const canOpenTabs = typeof hostShell()?.sidebarRight?.openTab === "function";
  return (
    <div
      className="flex items-center gap-2 border-b border-border/60 px-3 py-2"
      data-multica-side-preview-header=""
      title={issue.title}
    >
      <span className="shrink-0 text-caption font-medium text-foreground">{issue.identifier}</span>
      <span className="truncate text-caption text-muted-foreground">{issue.title}</span>
      {canOpenTabs ? <IssueWorktreeActions issueId={issueId} /> : null}
    </div>
  );
}

/**
 * Compact "Open worktree" + terminal buttons for one issue (S4).
 *
 * Resolves the latest task's worktree (`resolveWorkdirCopyTarget`), falling
 * back to the issue's project folder (`useSidebarFolder`). A task that ran on
 * another daemon than this host disables the buttons instead of opening a path
 * that does not exist locally, with the Termix hint as its tooltip.
 */
function IssueWorktreeActions({ issueId }: { issueId: string }) {
  const shell = hostShell();
  const wsId = useWorkspaceId();
  const shellDaemonId = shell?.daemonId ?? "";
  const { data: tasks } = useQuery({
    ...issueTasksOptions(issueId),
    enabled: wsId !== "" && shell !== null,
  });
  const { folder: projectFolder } = useSidebarFolder({
    workspaceId: wsId,
    projects: undefined,
    projectId: null,
    workspaceFolder: "",
    route: { view: "issue", issueId },
    daemonId: shellDaemonId,
  });
  const { data: runtimes } = useQuery({
    ...runtimeListOptions(wsId),
    enabled: wsId !== "" && shell !== null,
  });
  const target = useMemo(() => resolveWorkdirCopyTarget(tasks), [tasks]);
  const targetTask = useMemo(
    () => (target === undefined ? undefined : taskForWorkdir(tasks, target.path)),
    [tasks, target],
  );
  const workdir = target?.path ?? projectFolder;
  const remote = isOtherDaemonRun(targetTask, runtimes, shellDaemonId);
  const [note, setNote] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);

  if (shell === null) return null;
  if (workdir === null) return null;

  const open = async (kind: WorktreeTabKind): Promise<void> => {
    if (remote || busy) return;
    setBusy(true);
    setNote(null);
    try {
      await openWorktreeInSideTab(shell, workdir, kind);
    } catch (cause: unknown) {
      setNote(cause instanceof Error ? cause.message : String(cause));
    } finally {
      setBusy(false);
    }
  };

  const filesTitle = note ?? (remote ? REMOTE_WORKTREE_NOTE : "Open worktree in the side panel");
  const disabled = remote || busy;
  const buttonClass =
    "shrink-0 rounded border border-border px-1.5 py-0.5 text-caption text-muted-foreground hover:text-foreground disabled:cursor-not-allowed disabled:opacity-50";
  return (
    <span className="ml-auto flex shrink-0 items-center gap-1">
      <button
        type="button"
        data-open-worktree="files"
        className={buttonClass}
        disabled={disabled}
        title={filesTitle}
        aria-label={filesTitle}
        onClick={() => void open("files")}
      >
        Open worktree
      </button>
      <button
        type="button"
        data-open-worktree="terminal"
        className={buttonClass}
        disabled={disabled}
        title={filesTitle}
        aria-label={filesTitle}
        onClick={() => void open("terminal")}
      >
        Terminal
      </button>
    </span>
  );
}

function labelForView(view: SidePreviewTargetRef["view"]): string {
  switch (view) {
    case "agent":
      return "Agent";
    case "runtime":
      return "Runtime";
    case "skill":
      return "Skill";
    case "project":
      return "Project";
    default:
      return "Preview";
  }
}

/**
 * A preview target whose real side stack is not wired yet. The body header
 * keeps the identifier position consistent with the issue preview.
 */
function SidePreviewPending({ target }: { target: SidePreviewTargetRef }) {
  return (
    <div className="flex h-full flex-col">
      <div
        className="flex items-baseline gap-2 border-b border-border/60 px-3 py-2"
        data-multica-side-preview-header=""
      >
        <span className="shrink-0 text-caption font-medium text-foreground">{labelForView(target.view)}</span>
      </div>
      <div className="flex flex-1 flex-col items-center justify-center gap-2 p-6 text-center">
        <p className="text-body font-medium text-foreground">Preview unavailable</p>
        <p className="max-w-xs text-caption text-muted-foreground">
          This side view is not wired to the dsh preview yet.
        </p>
      </div>
    </div>
  );
}

/**
 * A preview tab with no target: a restored layout, or a tab dsh opened without
 * params. Says what it is instead of rendering an empty column.
 */
function SidePreviewEmpty() {
  return (
    <div className="flex h-full flex-col items-center justify-center gap-2 p-6 text-center">
      <p className="text-body font-medium text-foreground">No item open</p>
      <p className="max-w-xs text-caption text-muted-foreground">
        Open an item with Side preview and it shows here.
      </p>
    </div>
  );
}
