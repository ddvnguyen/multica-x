import * as vscode from "vscode";
import { listWorktrees, type Worktree } from "./git";

/**
 * One place an issue's work may live: a daemon run's `work_dir` (only when
 * the path exists on this machine) or a local `git worktree list` entry
 * whose branch belongs to the issue or its PR.
 */
export interface WorktreeCandidate {
  /** Display label: run `work_dir` or worktree `branch`. */
  label: string;
  /** Detail line: the absolute path. */
  path: string;
  /** Why this candidate is offered (run dir vs worktree branch). */
  source: "run" | "worktree";
  /** False when the path does not exist on this host: shown, not offered. */
  available: boolean;
}

export interface IssueRunDirs {
  listIssueRuns(issueId: string): Promise<Array<{ work_dir?: string; durable_work_dir?: string; branch_name?: string }>>;
  pathExists(path: string): Promise<boolean>;
}

const defaultFs = {
  async pathExists(path: string): Promise<boolean> {
    try {
      await vscode.workspace.fs.stat(vscode.Uri.file(path));
      return true;
    } catch {
      return false;
    }
  },
};

/**
 * Shrink a run row to the one worktree branch question: does this branch
 * belong to this issue's work. Task branches read
 * `agent/<agent>/<taskKey>` or `agent/<agent>/<conversationKey>`; the PR
 * branch is whatever the run delivered. Matching is deliberately loose — a
 * substring either way — because the host cannot resolve the issue↔run join
 * without a server round trip it must not pay on every QuickPick.
 */
export function worktreeMatchesIssue(branch: string, issueKey: string, prBranch?: string): boolean {
  const normalized = branch.toLowerCase();
  if (prBranch !== undefined && prBranch !== "" && normalized === prBranch.toLowerCase()) return true;
  const key = issueKey.toLowerCase().replace(/[^a-z0-9]/g, "");
  return key !== "" && normalized.includes(key);
}

/**
 * Candidates for "Open worktree": run `work_dir`s first (they are the exact
 * directory the agent used), then local worktree branches matching the issue
 * or its PR. A missing path is listed as unavailable, never offered — the
 * run happened on another machine.
 */
export async function collectWorktreeCandidates(
  issueId: string,
  issueKey: string,
  deps: IssueRunDirs,
  cwd: string | undefined,
  prBranch?: string,
): Promise<WorktreeCandidate[]> {
  const candidates: WorktreeCandidate[] = [];
  const seen = new Set<string>();
  const consider = async (path: string, label: string, source: "run" | "worktree"): Promise<void> => {
    if (path === "" || seen.has(path)) return;
    seen.add(path);
    const available = await deps.pathExists(path);
    candidates.push({ label, path, source, available });
  };
  let runs: Array<{ work_dir?: string; durable_work_dir?: string; branch_name?: string }> = [];
  try {
    runs = await deps.listIssueRuns(issueId);
  } catch {
    runs = [];
  }
  for (const run of runs) {
    if (run.work_dir !== undefined && run.work_dir !== "") {
      await consider(run.work_dir, run.work_dir, "run");
    }
    if (run.durable_work_dir !== undefined && run.durable_work_dir !== "") {
      await consider(run.durable_work_dir, run.durable_work_dir, "run");
    }
  }
  const worktrees = await listWorktrees(cwd);
  for (const worktree of filterWorktrees(worktrees, issueKey, prBranch)) {
    const label = worktree.branch === "" ? worktree.path : `${worktree.branch} — ${worktree.path}`;
    await consider(worktree.path, label, "worktree");
  }
  return candidates;
}

function filterWorktrees(worktrees: Worktree[], issueKey: string, prBranch?: string): Worktree[] {
  return worktrees.filter((worktree) => worktree.branch !== "" && worktreeMatchesIssue(worktree.branch, issueKey, prBranch));
}

/**
 * Ask where to open the worktree. "Keep current folder" is the default and
 * leaves the window untouched. Switching happens only through the choice the
 * person makes here — never implicitly.
 */
export type WorktreeChoice =
  | { kind: "keep" }
  | { kind: "switch"; path: string }
  | { kind: "window"; path: string }
  | { kind: "add"; path: string };

export async function pickWorktreeTarget(
  candidates: WorktreeCandidate[],
  showQuickPick: typeof vscode.window.showQuickPick = vscode.window.showQuickPick,
): Promise<WorktreeChoice | undefined> {
  const available = candidates.filter((candidate) => candidate.available);
  const items: Array<vscode.QuickPickItem & { path?: string }> = [
    { label: "$(folder) Keep current folder", description: "default — leave this window untouched" },
  ];
  for (const candidate of candidates) {
    items.push({
      label: candidate.available ? `$(folder-opened) ${candidate.label}` : `$(circle-slash) ${candidate.label} (unavailable)`,
      description: candidate.path,
      detail: candidate.available ? undefined : "Path does not exist on this machine",
      path: candidate.available ? candidate.path : undefined,
    });
  }
  if (available.length === 0) {
    await vscode.window.showInformationMessage("No worktree found for this issue on this machine.");
    return undefined;
  }
  const picked = await showQuickPick(items, {
    title: "Open worktree",
    placeHolder: "Keep this window, or open the issue's folder…",
    ignoreFocusOut: true,
  });
  if (picked === undefined || picked.path === undefined) return { kind: "keep" };
  const path = picked.path;
  const action = await showQuickPick(
    [
      { label: "$(window) Switch this window", description: path },
      { label: "$(empty-window) New window", description: path },
      { label: "$(add) Add folder to workspace", description: path },
    ],
    { title: "Open worktree", placeHolder: path, ignoreFocusOut: true },
  );
  if (action === undefined) return { kind: "keep" };
  if (action.label.startsWith("$(empty-window)")) return { kind: "window", path };
  if (action.label.startsWith("$(add)")) return { kind: "add", path };
  return { kind: "switch", path };
}

/**
 * Carry out the choice. Switching folders keeps the Multica connection and
 * open tabs: both live in global state and the serializer revives them, so
 * this only moves the window.
 */
export async function applyWorktreeChoice(choice: WorktreeChoice): Promise<void> {
  switch (choice.kind) {
    case "keep":
      return;
    case "switch":
      await vscode.commands.executeCommand("vscode.openFolder", vscode.Uri.file(choice.path), false);
      return;
    case "window":
      await vscode.commands.executeCommand("vscode.openFolder", vscode.Uri.file(choice.path), true);
      return;
    case "add": {
      const folders = vscode.workspace.workspaceFolders ?? [];
      await vscode.workspace.updateWorkspaceFolders(folders.length, null, { uri: vscode.Uri.file(choice.path) });
      return;
    }
  }
}

export const __testOnly = { defaultFs, filterWorktrees };
