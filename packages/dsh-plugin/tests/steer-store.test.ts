import type { AgentTask } from "../src/fork";
import { beforeEach, describe, expect, it, vi } from "vitest";
import {
  addQueued,
  isSteerableTask,
  queuedFor,
  removeQueued,
  resetSteerStore,
  selectOwnedSession,
  selectSessionIndicator,
  setAgentTasks,
  subscribe,
  TASK_SUPPLEMENT_CAPABILITY,
} from "../src/client/steer-store";

/** Only the fields the ownership map reads; the rest of the row is noise here. */
function task(overrides: Partial<AgentTask> & { id: string }): AgentTask {
  return {
    issue_id: "issue-1",
    agent_id: "agent-1",
    status: "running",
    supplement_capability: TASK_SUPPLEMENT_CAPABILITY,
    can_supplement: true,
    session_id: "sess-1",
    ...overrides,
  } as unknown as AgentTask;
}

describe("isSteerableTask", () => {
  it("accepts a running task that negotiated the capability", () => {
    expect(isSteerableTask(task({ id: "t-1" }))).toBe(true);
  });

  it("declines a run that is not running", () => {
    for (const status of ["queued", "dispatched", "completed", "failed", "cancelled"] as const) {
      expect(isSteerableTask(task({ id: "t-1", status }))).toBe(false);
    }
  });

  it("declines a run without the capability or without permission", () => {
    expect(isSteerableTask(task({ id: "t-1", supplement_capability: null as never }))).toBe(false);
    expect(isSteerableTask(task({ id: "t-1", supplement_capability: "task-supplement-v0" }))).toBe(false);
    expect(isSteerableTask(task({ id: "t-1", can_supplement: false }))).toBe(false);
    // Undefined is "the server did not say", which is not a yes.
    expect(isSteerableTask(task({ id: "t-1", can_supplement: undefined }))).toBe(false);
  });
});

describe("ownership map", () => {
  beforeEach(() => {
    resetSteerStore();
  });

  it("maps a running task's session to the turn that owns it", () => {
    setAgentTasks([task({ id: "t-1" })]);
    expect(selectOwnedSession("sess-1")).toEqual({
      taskId: "t-1",
      issueId: "issue-1",
      agentId: "agent-1",
    });
  });

  it("declines a session with no running owner", () => {
    setAgentTasks([task({ id: "t-1", status: "completed" })]);
    expect(selectOwnedSession("sess-1")).toBeNull();
    expect(selectOwnedSession("sess-other")).toBeNull();
    expect(selectOwnedSession(undefined)).toBeNull();
    expect(selectOwnedSession(null)).toBeNull();
  });

  it("ignores rows whose session is missing or blank", () => {
    setAgentTasks([
      task({ id: "t-1", session_id: undefined }),
      task({ id: "t-2", session_id: "   " }),
    ]);
    expect(selectOwnedSession("")).toBeNull();
    expect(selectOwnedSession("   ")).toBeNull();
  });

  it("declines a session two running tasks claim, rather than guessing", () => {
    setAgentTasks([task({ id: "t-1" }), task({ id: "t-2" })]);
    expect(selectOwnedSession("sess-1")).toBeNull();
  });

  it("takes the session over again once the clash resolves", () => {
    setAgentTasks([task({ id: "t-1" }), task({ id: "t-2" })]);
    expect(selectOwnedSession("sess-1")).toBeNull();
    setAgentTasks([task({ id: "t-2" })]);
    expect(selectOwnedSession("sess-1")?.taskId).toBe("t-2");
  });

  it("replaces the map from each snapshot instead of accumulating", () => {
    setAgentTasks([task({ id: "t-1" })]);
    setAgentTasks([task({ id: "t-2", session_id: "sess-2" })]);
    expect(selectOwnedSession("sess-1")).toBeNull();
    expect(selectOwnedSession("sess-2")?.taskId).toBe("t-2");
  });

  it("clears the map for a null or empty snapshot", () => {
    setAgentTasks([task({ id: "t-1" })]);
    setAgentTasks(null);
    expect(selectOwnedSession("sess-1")).toBeNull();
  });

  it("keeps each workspace's scope and selects only the active workspace (S4)", () => {
    // Each workspace snapshot owns its own scope: switching moct -> hydrainfer
    // does not mark moct's turn ended in its scope, but the shell selectors
    // answer from the active workspace only, so moct's chip does not linger
    // as a stale "running" (or open its issue in hydrainfer).
    setAgentTasks([task({ id: "t-1", session_id: "sess-moct" })], "ws-moct");
    expect(selectSessionIndicator("sess-moct")?.status).toBe("running");

    setAgentTasks([task({ id: "t-2", session_id: "sess-hydra" })], "ws-hydra");
    expect(selectSessionIndicator("sess-hydra")?.status).toBe("running");
    expect(selectSessionIndicator("sess-moct")).toBeNull();
    expect(selectOwnedSession("sess-moct")).toBeNull();

    // Switching back restores moct's own scope until its own snapshot lands.
    setAgentTasks([task({ id: "t-1", session_id: "sess-moct" })], "ws-moct");
    expect(selectSessionIndicator("sess-moct")?.status).toBe("running");
    expect(selectSessionIndicator("sess-hydra")).toBeNull();
    setAgentTasks(
      [task({ id: "t-1", status: "completed", session_id: "sess-moct" })],
      "ws-moct",
    );
    expect(selectSessionIndicator("sess-moct")?.status).toBe("ended");
  });

  it("notifies subscribers only when the ownership actually changes", () => {
    const listener = vi.fn();
    const unsubscribe = subscribe(listener);

    setAgentTasks([task({ id: "t-1" })]);
    expect(listener).toHaveBeenCalledTimes(1);

    // Same owner, fresh objects: the poller re-reads every 30s and must not
    // repaint the composer for a snapshot that says nothing new.
    setAgentTasks([task({ id: "t-1" })]);
    expect(listener).toHaveBeenCalledTimes(1);

    setAgentTasks([task({ id: "t-1", agent_id: "agent-2" })]);
    expect(listener).toHaveBeenCalledTimes(2);

    unsubscribe();
    setAgentTasks([]);
    expect(listener).toHaveBeenCalledTimes(2);
  });

  it("tracks running and ended state for selectSessionIndicator, and clears on clash", () => {
    setAgentTasks([task({ id: "t-1", issue_identifier: "M-846" })]);
    expect(selectSessionIndicator("sess-1")).toEqual({
      owner: {
        taskId: "t-1",
        issueId: "issue-1",
        issueIdentifier: "M-846",
        agentId: "agent-1",
      },
      status: "running",
    });

    // Run ends: selectOwnedSession becomes null, indicator transitions to ended.
    setAgentTasks([task({ id: "t-1", status: "completed", issue_identifier: "M-846" })]);
    expect(selectOwnedSession("sess-1")).toBeNull();
    expect(selectSessionIndicator("sess-1")).toEqual({
      owner: {
        taskId: "t-1",
        issueId: "issue-1",
        issueIdentifier: "M-846",
        agentId: "agent-1",
      },
      status: "ended",
    });

    // Two running owners clash: both selectOwnedSession and selectSessionIndicator decline.
    setAgentTasks([task({ id: "t-1" }), task({ id: "t-2" })]);
    expect(selectSessionIndicator("sess-1")).toBeNull();
  });
});

describe("queued supplements", () => {
  beforeEach(() => {
    resetSteerStore();
  });

  const row = {
    commentId: "c-1",
    taskId: "t-1",
    content: "please also fix the tests",
    mode: "queue" as const,
    status: "pending",
  };

  it("keeps rows per task, oldest first", () => {
    addQueued(row);
    addQueued({ ...row, commentId: "c-2", content: "second" });
    expect(queuedFor("t-1").map((r) => r.commentId)).toEqual(["c-1", "c-2"]);
    expect(queuedFor("t-2")).toEqual([]);
  });

  it("ignores a row it already holds", () => {
    addQueued(row);
    const listener = vi.fn();
    subscribe(listener);
    addQueued(row);
    expect(queuedFor("t-1")).toHaveLength(1);
    expect(listener).not.toHaveBeenCalled();
  });

  it("drops a row on remove, and ignores an unknown one", () => {
    addQueued(row);
    removeQueued("t-1", "c-missing");
    expect(queuedFor("t-1")).toHaveLength(1);
    removeQueued("t-1", "c-1");
    expect(queuedFor("t-1")).toEqual([]);
  });
});
