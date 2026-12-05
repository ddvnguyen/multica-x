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
  it("groups inbox by issue like the app: archived/snoozed out, one row each", async () => {
    const { visibleInboxRows } = await import("./trees");
    const rows = visibleInboxRows([
      { id: "a1", title: "First", read: false, archived: false, created_at: "2026-12-05T01:00:00Z", issue_id: "x", issue_identifier: "M-1" },
      { id: "a2", title: "Second", read: false, archived: false, created_at: "2026-12-05T02:00:00Z", issue_id: "x", issue_identifier: "M-1" },
      { id: "b1", title: "Archived", read: true, archived: true, created_at: "2026-12-05T03:00:00Z", issue_id: "y", issue_identifier: "M-2" },
      { id: "c1", title: "Snoozed", read: false, archived: false, created_at: "2026-12-05T04:00:00Z", snoozed_until: "2999-01-01T00:00:00Z", issue_id: "z", issue_identifier: "M-3" },
    ]);
    // Raw rows: 4. Visible: one (M-1's newest). Badge comes from the
    // summary, not row counts: 718 raw rows render as 148.
    expect(rows.map((row) => row.id)).toEqual(["a2"]);
  });

  it("resolves decision UUIDs to M-123 titles, keeping raw rows on failure", async () => {
    const { resolveDecisionRows } = await import("./trees");
    vi.spyOn(api, "getIssue").mockResolvedValue({ identifier: "M-748", title: "Move services" } as never);
    const resolved = await resolveDecisionRows(context() as never, [
      { kind: "question", source_id: "s-1", issue_id: "11111111-1111-1111-1111-111111111111", issue_title: "", status: "pending" },
      { kind: "question", source_id: "s-2", issue_id: "M-749", issue_title: "Raw", status: "pending" },
    ]);
    expect(resolved).toEqual([
      { identifier: "M-748", title: "Move services" },
      { identifier: "M-749", title: "Raw" },
    ]);
    vi.restoreAllMocks();
  });

  it("lists issues under their status and counts pending_count", async () => {
    vi.spyOn(api, "listInbox").mockResolvedValue([
      { id: "i-1", title: "Mentioned you", read: false, archived: false, created_at: "2026-12-05T00:00:00Z", issue_id: "x", issue_identifier: "M-1" },
    ]);
    vi.spyOn(api, "getUnreadCount").mockResolvedValue(1);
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
      { id: "i-1", title: "Mentioned you", read: false, archived: false, created_at: "2026-12-05T00:00:00Z", issue_id: "x", issue_identifier: "M-1" },
    ]);
    vi.spyOn(api, "getUnreadCount").mockResolvedValue(1);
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
    vi.spyOn(api, "getUnreadCount").mockRejectedValue(new Error("nope"));
    vi.spyOn(api, "listDecisions").mockRejectedValue(new Error("nope"));
    vi.spyOn(api, "listMyIssues").mockRejectedValue(new Error("nope"));
    const trees = new ShellTrees(context(), socket());
    await trees.refresh();
    expect(trees.isSignedIn()).toBe(false);
    expect(trees.getUnread()).toBe(0);
    vi.restoreAllMocks();
  });
});
