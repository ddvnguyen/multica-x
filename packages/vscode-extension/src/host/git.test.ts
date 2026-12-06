// @vitest-environment node
import { describe, expect, it } from "vitest";
import { parseWorktrees } from "./git";

describe("parseWorktrees", () => {
  it("parses paths and branch names", () => {
    const output = [
      "worktree /repo/main",
      "HEAD abc123",
      "branch refs/heads/main",
      "",
      "worktree /repo/wt-1",
      "HEAD def456",
      "branch refs/heads/agent/codebuddy/abc123",
      "",
    ].join("\n");
    const parsed = parseWorktrees(output);
    expect(parsed).toHaveLength(2);
    expect(parsed[0]).toEqual({ path: "/repo/main", branch: "main", locked: false, prunable: false });
    expect(parsed[1]?.branch).toBe("agent/codebuddy/abc123");
  });

  it("marks detached, locked and prunable worktrees", () => {
    const output = [
      "worktree /repo/detached",
      "HEAD abc123",
      "detached",
      "locked",
      "",
      "worktree /repo/gone",
      "HEAD abc123",
      "branch refs/heads/agent/x/y",
      "prunable",
      "",
    ].join("\n");
    const parsed = parseWorktrees(output);
    expect(parsed[0]).toEqual({ path: "/repo/detached", branch: "", locked: true, prunable: false });
    expect(parsed[1]).toEqual({
      path: "/repo/gone",
      branch: "agent/x/y",
      locked: false,
      prunable: true,
    });
  });

  it("returns empty for empty output", () => {
    expect(parseWorktrees("")).toEqual([]);
  });
});
