// @vitest-environment node
import { describe, expect, it, vi } from "vitest";
import { ShellTrees } from "./trees";
import * as api from "./api";

function context() {
  return { globalState: { get: () => undefined, update: async () => {} } } as never;
}

function socket() {
  return {
    onFrame: () => ({ dispose: () => {} }),
    onStatus: () => ({ dispose: () => {} }),
  } as never;
}

describe("ShellTrees.refresh (review item 5)", () => {
  it("lists issues under their status and counts pending_count", async () => {
    vi.spyOn(api, "listInbox").mockResolvedValue([
      { id: "i-1", title: "Mentioned you", read: false, issue_id: "x", issue_identifier: "M-1" },
    ]);
    vi.spyOn(api, "listDecisions").mockResolvedValue({
      items: [
        { kind: "question", source_id: "s-1", issue_id: "M-3", issue_title: "Pick", status: "answered" },
        { kind: "question", source_id: "s-2", issue_id: "M-4", issue_title: "Pick 2", status: "answered" },
      ],
      pending_count: 7,
    });
    vi.spyOn(api, "listMyIssues").mockResolvedValue([
      { id: "a", identifier: "M-4", title: "Mine", status: "in_progress" },
    ]);
    const trees = new ShellTrees(context(), socket());
    await trees.refresh();
    // pending_count wins even when the visible window is all-answered.
    expect(trees.getPendingDecisions()).toBe(7);
    expect(trees.getUnread()).toBe(1);
    expect(trees.isSignedIn()).toBe(true);
    vi.restoreAllMocks();
  });

  it("keeps the good lists and stays signed in when one read fails", async () => {
    vi.spyOn(api, "listInbox").mockResolvedValue([
      { id: "i-1", title: "Mentioned you", read: false, issue_id: "x", issue_identifier: "M-1" },
    ]);
    // The regression: decisions answered 400 on the slug and blanked the
    // whole shell. One failed read must not blank the others.
    vi.spyOn(api, "listDecisions").mockRejectedValue(new Error("400"));
    vi.spyOn(api, "listMyIssues").mockResolvedValue([
      { id: "a", identifier: "M-4", title: "Mine", status: "in_progress" },
    ]);
    const trees = new ShellTrees(context(), socket());
    await trees.refresh();
    expect(trees.isSignedIn()).toBe(true);
    expect(trees.getUnread()).toBe(1);
    expect(trees.getPendingDecisions()).toBe(0);
    vi.restoreAllMocks();
  });

  it("stays signed out when the API refuses", async () => {
    vi.spyOn(api, "listInbox").mockRejectedValue(new Error("nope"));
    vi.spyOn(api, "listDecisions").mockRejectedValue(new Error("nope"));
    vi.spyOn(api, "listMyIssues").mockRejectedValue(new Error("nope"));
    const trees = new ShellTrees(context(), socket());
    await trees.refresh();
    expect(trees.isSignedIn()).toBe(false);
    expect(trees.getUnread()).toBe(0);
    vi.restoreAllMocks();
  });
});
