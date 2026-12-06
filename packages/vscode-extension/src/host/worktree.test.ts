// @vitest-environment node
import * as vscode from "vscode";
import { describe, expect, it, vi } from "vitest";
import { collectWorktreeCandidates, pickWorktreeTarget, worktreeMatchesIssue } from "./worktree";

describe("worktreeMatchesIssue", () => {
  it("matches a PR branch exactly", () => {
    expect(worktreeMatchesIssue("feature/moct-login", "M-1", "feature/moct-login")).toBe(true);
  });

  it("matches loosely on the key", () => {
    expect(worktreeMatchesIssue("agent/codebuddy/m742-work", "M-742", undefined)).toBe(true);
  });

  it("rejects unrelated branches", () => {
    expect(worktreeMatchesIssue("main", "M-742", "feature/other")).toBe(false);
  });
});

describe("collectWorktreeCandidates", () => {
  // A cwd outside any repo: `git worktree list` fails there, so local
  // branches cannot leak into these assertions.
  const noRepo = "/nonexistent-m742-outside-any-repo";
  it("lists run dirs first, then matching worktrees, deduped", async () => {
    const deps = {
      listIssueRuns: async () => [
        { work_dir: "/wt/run-a", branch_name: "agent/x/a" },
        { work_dir: "/wt/run-a", branch_name: "agent/x/a" },
      ],
      pathExists: async () => true,
    };
    const candidates = await collectWorktreeCandidates("id-1", "M-742", deps, noRepo, undefined);
    expect(candidates.filter((c) => c.source === "run").map((c) => c.path)).toEqual(["/wt/run-a"]);
  });

  it("marks missing paths unavailable instead of dropping them", async () => {
    const deps = {
      listIssueRuns: async () => [{ work_dir: "/remote/only" }],
      pathExists: async () => false,
    };
    const candidates = await collectWorktreeCandidates("id-1", "M-742", deps, noRepo, undefined);
    expect(candidates).toHaveLength(1);
    expect(candidates[0]?.available).toBe(false);
  });

  it("survives a failed runs listing", async () => {
    const deps = {
      listIssueRuns: async () => {
        throw new Error("down");
      },
      pathExists: async () => true,
    };
    const candidates = await collectWorktreeCandidates("id-1", "M-742", deps, noRepo, undefined);
    expect(candidates).toEqual([]);
  });
});

describe("pickWorktreeTarget", () => {
  it("reports when nothing exists on this machine", async () => {
    const original = vscode.window.showInformationMessage;
    const showInformationMessage = vi.fn(async () => {});
    (vscode.window as unknown as Record<string, unknown>).showInformationMessage = showInformationMessage;
    try {
      const choice = await pickWorktreeTarget(
        [{ label: "/remote", path: "/remote", source: "run", available: false }],
        (async () => undefined) as never,
      );
      expect(choice).toBe(undefined);
      expect(showInformationMessage).toHaveBeenCalled();
    } finally {
      (vscode.window as unknown as Record<string, unknown>).showInformationMessage = original;
    }
  });

  it("keep leaves the folder untouched", async () => {
    const showQuickPick = (async () => ({ label: "keep", path: undefined })) as never;
    const choice = await pickWorktreeTarget(
      [{ label: "a", path: "/wt/a", source: "run", available: true }],
      showQuickPick,
    );
    expect(choice).toEqual({ kind: "keep" });
  });
});
