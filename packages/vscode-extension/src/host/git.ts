import { execFile } from "node:child_process";

/**
 * A local git worktree: one checked-out branch at one path.
 *
 * `branch` is empty when the worktree is detached (plain `git worktree list`
 * shows that as `(detached HEAD)`). `locked`/`prunable` come from the
 * `locked`/`prunable` markers in the porcelain output.
 */
export interface Worktree {
  path: string;
  branch: string;
  locked: boolean;
  prunable: boolean;
}

/**
 * Parse `git worktree list --porcelain` (`worktree <path>`, `branch
 * <ref>`, `locked`, `prunable`, blank line between entries). Anything else —
 * `bare`, `HEAD <sha>`, `detached` — is skipped, so a future git version
 * adding a field cannot break the parse.
 */
export function parseWorktrees(output: string): Worktree[] {
  const worktrees: Worktree[] = [];
  let current: Worktree | undefined;
  const flush = (): void => {
    if (current !== undefined) worktrees.push(current);
    current = undefined;
  };
  for (const raw of output.split("\n")) {
    const line = raw.trimEnd();
    if (line === "") {
      flush();
      continue;
    }
    if (line.startsWith("worktree ")) {
      flush();
      current = { path: line.slice("worktree ".length), branch: "", locked: false, prunable: false };
    } else if (line.startsWith("branch ") && current !== undefined) {
      const ref = line.slice("branch ".length);
      current.branch = ref.startsWith("refs/heads/") ? ref.slice("refs/heads/".length) : ref;
    } else if (line === "locked" && current !== undefined) {
      current.locked = true;
    } else if (line === "prunable" && current !== undefined) {
      current.prunable = true;
    }
  }
  flush();
  return worktrees;
}

/**
 * List the worktrees of the repo holding `cwd`. Empty when git is missing,
 * `cwd` is not in a repo, or the list fails.
 */
export function listWorktrees(cwd: string | undefined): Promise<Worktree[]> {
  const { promise, resolve } = Promise.withResolvers<Worktree[]>();
  execFile("git", ["worktree", "list", "--porcelain"], { cwd }, (error, stdout) => {
    // `git worktree list` exits non-zero outside a repo: an ordinary state
    // for a folder with no code checkout, not an error the caller surfaces.
    resolve(error !== null && error !== undefined ? [] : parseWorktrees(stdout));
  });
  return promise;
}

/**
 * The branch checked out at `cwd`. Empty when git is missing, `cwd` is not
 * a repo, or HEAD is detached — all ordinary states, not errors.
 */
export function currentBranch(cwd: string | undefined): Promise<string> {
  const { promise, resolve } = Promise.withResolvers<string>();
  execFile("git", ["branch", "--show-current"], { cwd }, (error, stdout) => {
    resolve(error !== null && error !== undefined ? "" : stdout.trim());
  });
  return promise;
}
