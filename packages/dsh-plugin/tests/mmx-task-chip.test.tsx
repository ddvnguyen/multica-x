// @vitest-environment jsdom
import React from "react";
import { createRoot } from "react-dom/client";
import { act } from "react";
import { beforeEach, describe, expect, it, vi } from "vitest";
import type { AgentTask } from "../src/fork";
import type { HostCreateElement } from "../src/client/seat";
import { createMmxTaskChip } from "../src/client/mmx-task-chip";
import { resetSteerStore, setAgentTasks, TASK_SUPPLEMENT_CAPABILITY } from "../src/client/steer-store";
import { bindShell } from "../src/client/shell";
import { configureHostShell, resetHostShell } from "../src/client/shell-runtime";
import type { SidebarRightLike } from "../src/client/shell-link";

function task(overrides: Partial<AgentTask> & { id: string }): AgentTask {
  return {
    issue_id: "issue-846",
    issue_identifier: "M-846",
    agent_id: "agent-1",
    status: "running",
    supplement_capability: TASK_SUPPLEMENT_CAPABILITY,
    can_supplement: true,
    session_id: "sess-1",
    ...overrides,
  } as unknown as AgentTask;
}

describe("MmxTaskChip", () => {
  let container: HTMLDivElement;

  beforeEach(() => {
    resetSteerStore();
    bindShell(null);
    resetHostShell();
    container = document.createElement("div");
    document.body.appendChild(container);
  });

  function mount(sessionId?: string) {
    const Chip = createMmxTaskChip(React.createElement as unknown as HostCreateElement);
    const root = createRoot(container);
    act(() => {
      root.render(React.createElement(Chip as React.ComponentType<{ sessionId?: string }>, { sessionId }));
    });
    return () => {
      act(() => root.unmount());
      container.remove();
    };
  }

  it("renders nothing when the session has no MMX owner or two clashing owners", () => {
    const unmount = mount("sess-1");
    expect(container.querySelector("[data-mmx-task-chip]")).toBeNull();

    setAgentTasks([task({ id: "t-1" }), task({ id: "t-2" })]);
    expect(container.querySelector("[data-mmx-task-chip]")).toBeNull();
    unmount();
  });

  it("shows running dot and transitions to ended when the run finishes", () => {
    setAgentTasks([task({ id: "t-1" })]);
    const unmount = mount("sess-1");

    const chip = container.querySelector("[data-mmx-task-chip]") as HTMLButtonElement | null;
    expect(chip).not.toBeNull();
    expect(chip?.dataset.mmxTaskStatus).toBe("running");
    expect(chip?.textContent).toBe("MMX · M-846");
    expect(chip?.querySelector("[data-mmx-task-dot]")).not.toBeNull();

    setAgentTasks([task({ id: "t-1", status: "completed" })]);
    const endedChip = container.querySelector("[data-mmx-task-chip]") as HTMLButtonElement | null;
    expect(endedChip?.dataset.mmxTaskStatus).toBe("ended");
    expect(endedChip?.textContent).toBe("MMX · M-846 · ended");
    expect(endedChip?.querySelector("[data-mmx-task-dot]")).toBeNull();
    unmount();
  });

  it("offers a Worktree button that opens the built-in files tab for the session (S4)", () => {
    const openTab = vi.fn();
    const sidebarRight: SidebarRightLike = {
      mounted: { getSnapshot: () => undefined, subscribe: () => () => {} },
      toggleExpanded: () => {},
      isExpanded: () => false,
      hostPanel: () => () => {},
      selectHostedSession: () => () => {},
      openTab,
    };
    configureHostShell({
      sidebarRight,
      workspaces: null,
      sessions: null,
      panelInfo: null,
      daemonId: "d-1",
      sidePreviewKind: null,
    });

    const unmount = mount("sess-1");
    const worktree = container.querySelector("[data-mmx-worktree]") as HTMLButtonElement | null;
    expect(worktree).not.toBeNull();
    worktree?.click();
    expect(openTab).toHaveBeenCalledWith("files", { revealIfOpened: true });
    unmount();
  });

  it("navigates to the MMX issue in the island when clicked", () => {
    const selectPanel = vi.fn();
    bindShell({
      layout: {
        panelInfo: {
          getSnapshot: () => ({ activePanelId: "conversation" }),
          subscribe: () => () => {},
        },
        selectPanel,
        toggleSidebar: () => {},
      } as never,
      panelOfFamily: new Map([["issues", "multica"]]),
    });

    setAgentTasks([task({ id: "t-1" })]);
    const unmount = mount("sess-1");

    const chip = container.querySelector("[data-mmx-task-chip]") as HTMLButtonElement;
    chip.click();
    expect(selectPanel).toHaveBeenCalledWith("multica");
    unmount();
  });
});
