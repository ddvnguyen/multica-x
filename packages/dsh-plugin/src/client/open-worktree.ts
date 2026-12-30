import type { AgentTask } from "../fork";
import { prepareHostedColumn } from "./hosted-column";
import type { ShellBridge } from "./shell-runtime";

/**
 * Open a worktree in dsh's built-in side tab (S4).
 *
 * The side panel's Files and Terminal views edit the folder of the Session
 * named for the hosted column, so the same `prepareHostedColumn` sequence the
 * side-preview uses runs first: it matches or creates the dsh Workspace for
 * the worktree path, names the Session the column edits, and fails loudly when
 * the build cannot host the column beside MMX. Then the built-in tab kind is
 * opened (or revealed if already open).
 */

export type WorktreeTabKind = "files" | "terminal";

/** Copy shown when the task's worktree lives on another daemon. */
export const REMOTE_WORKTREE_NOTE = "On another host — use Termix";

/** Copy shown when no worktree or project folder resolves. */
export const NO_WORKTREE_FOLDER_NOTE = "No worktree folder";

/** Whether this host can open built-in side tabs beside a hosted panel. */
export function canOpenWorktreeTab(shell: ShellBridge | null): boolean {
  return typeof shell?.sidebarRight?.openTab === "function";
}

/**
 * Open `folder` in the built-in `files` or `terminal` side tab.
 *
 * @throws when the host has no right sidebar/openTab seam, when no folder is
 * given, or when the hosted column refuses the press.
 */
export async function openWorktreeInSideTab(
  shell: ShellBridge,
  folder: string,
  kind: WorktreeTabKind = "files",
): Promise<void> {
  const { sidebarRight } = shell;
  if (sidebarRight === null) {
    throw new Error("this dsh build has no right sidebar");
  }
  const openTab = sidebarRight.openTab;
  if (typeof openTab !== "function") {
    throw new Error("this dsh build cannot open side tabs");
  }
  const target = folder.trim();
  if (target === "") throw new Error("no worktree folder to open");
  await prepareHostedColumn(
    {
      sidebarRight,
      workspaces: shell.workspaces,
      sessions: shell.sessions,
      panelInfo: shell.panelInfo,
    },
    target,
  );
  openTab.call(sidebarRight, kind, { revealIfOpened: true });
}

/**
 * Open the built-in `files` tab for the current dsh Session.
 *
 * A Conversation's own sidebar is already pointed at that session's folder, so
 * no hosted-column retarget is needed; only the openTab seam is required.
 */
export function openSessionWorktreeTab(shell: ShellBridge | null): boolean {
  const sidebarRight = shell?.sidebarRight ?? null;
  const openTab = sidebarRight?.openTab;
  if (sidebarRight === null || typeof openTab !== "function") return false;
  openTab.call(sidebarRight, "files", { revealIfOpened: true });
  return true;
}

/** The task whose reported workdir is `path`, newest first, when any. */
export function taskForWorkdir(
  tasks: readonly AgentTask[] | undefined,
  path: string,
): AgentTask | undefined {
  const target = path.trim();
  if (target === "" || tasks === undefined) return undefined;
  let latest: AgentTask | undefined;
  for (const task of tasks) {
    const matches =
      task.work_dir?.trim() === target ||
      task.durable_work_dir?.trim() === target;
    if (!matches) continue;
    if (latest === undefined || task.created_at > latest.created_at) {
      latest = task;
    }
  }
  return latest;
}

export interface RuntimeHostLike {
  id: string;
  daemon_id?: string | null;
}

/**
 * Whether a run executed on a daemon other than this host's.
 *
 * Permissive by default: an unknown host daemon id, an unknown runtime, or a
 * runtime without a daemon id never blocks the action. Only a known, different
 * daemon reports true, so the island disables the button rather than opening a
 * path that does not exist locally.
 */
export function isOtherDaemonRun(
  task: Pick<AgentTask, "runtime_id"> | undefined,
  runtimes: readonly RuntimeHostLike[] | undefined,
  shellDaemonId: string,
): boolean {
  const mine = shellDaemonId.trim().toLowerCase();
  if (mine === "" || task === undefined) return false;
  const runtimeId = task.runtime_id?.trim() ?? "";
  if (runtimeId === "") return false;
  const runtime = (runtimes ?? []).find((entry) => entry.id === runtimeId);
  const daemon = (runtime?.daemon_id ?? "").trim().toLowerCase();
  return daemon !== "" && daemon !== mine;
}
