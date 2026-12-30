import { beforeEach, describe, expect, it, vi } from "vitest";

vi.mock("../src/client/hosted-column", () => ({
  prepareHostedColumn: vi.fn(async () => {}),
}));

import { prepareHostedColumn } from "../src/client/hosted-column";
import type { ShellBridge } from "../src/client/shell-runtime";
import type { SidebarRightLike } from "../src/client/shell-link";
import type { AgentTask } from "../src/fork";
import {
  canOpenWorktreeTab,
  isOtherDaemonRun,
  openSessionWorktreeTab,
  openWorktreeInSideTab,
  taskForWorkdir,
} from "../src/client/open-worktree";

function sidebarRight(overrides: Partial<SidebarRightLike> = {}): SidebarRightLike {
  return {
    mounted: { getSnapshot: () => undefined, subscribe: () => () => {} },
    toggleExpanded: () => {},
    isExpanded: () => false,
    hostPanel: () => () => {},
    selectHostedSession: () => () => {},
    openTab: vi.fn(),
    ...overrides,
  };
}

function shell(overrides: Partial<ShellBridge> = {}): ShellBridge {
  return {
    sidebarRight: sidebarRight(),
    workspaces: {
      list: { getSnapshot: () => ({ items: [] }), subscribe: () => () => {} },
      create: async () => ({ workspaceId: "w-1", path: "", sessionIds: [] }),
    },
    sessions: {
      list: { getSnapshot: () => ({ byId: {} }), subscribe: () => () => {} },
      create: async () => "s-1",
    },
    panelInfo: null,
    daemonId: "d-1",
    sidePreviewKind: null,
    ...overrides,
  };
}

beforeEach(() => {
  vi.clearAllMocks();
});

describe("openWorktreeInSideTab", () => {
  it("prepares the hosted column for the worktree folder and opens files", async () => {
    const faces = shell();
    await openWorktreeInSideTab(faces, "/srv/worktrees/M-1158");

    expect(prepareHostedColumn).toHaveBeenCalledWith(
      {
        sidebarRight: faces.sidebarRight,
        workspaces: faces.workspaces,
        sessions: faces.sessions,
        panelInfo: null,
      },
      "/srv/worktrees/M-1158",
    );
    expect(faces.sidebarRight?.openTab).toHaveBeenCalledWith("files", {
      revealIfOpened: true,
    });
  });

  it("opens the built-in terminal tab when asked", async () => {
    const faces = shell();
    await openWorktreeInSideTab(faces, "/srv/worktrees/M-1158", "terminal");

    expect(faces.sidebarRight?.openTab).toHaveBeenCalledWith("terminal", {
      revealIfOpened: true,
    });
  });

  it("throws when the host cannot open side tabs and never prepares the column", async () => {
    const faces = shell({ sidebarRight: sidebarRight({ openTab: undefined }) });
    expect(canOpenWorktreeTab(faces)).toBe(false);
    await expect(openWorktreeInSideTab(faces, "/srv/repo")).rejects.toThrow(
      /cannot open side tabs/,
    );
    expect(prepareHostedColumn).not.toHaveBeenCalled();
  });

  it("rejects a blank folder path", async () => {
    const faces = shell();
    await expect(openWorktreeInSideTab(faces, "   ")).rejects.toThrow(
      /no worktree folder/,
    );
  });
});

describe("openSessionWorktreeTab", () => {
  it("reveals the built-in files tab for the session", () => {
    const faces = shell();
    expect(openSessionWorktreeTab(faces)).toBe(true);
    expect(faces.sidebarRight?.openTab).toHaveBeenCalledWith("files", {
      revealIfOpened: true,
    });
  });

  it("is a no-op without the openTab seam", () => {
    expect(openSessionWorktreeTab(shell({ sidebarRight: null }))).toBe(false);
  });
});

describe("daemon locality", () => {
  const task = { runtime_id: "rt-1" } as Pick<AgentTask, "runtime_id">;
  const runtimes = [
    { id: "rt-1", daemon_id: "daemon-a" },
    { id: "rt-2", daemon_id: "daemon-b" },
  ];

  it("flags a task that ran on another daemon", () => {
    expect(isOtherDaemonRun(task, runtimes, "daemon-b")).toBe(true);
    expect(isOtherDaemonRun(task, runtimes, "DAEMON-A")).toBe(false);
  });

  it("is permissive when the host daemon or runtime is unknown", () => {
    expect(isOtherDaemonRun(task, runtimes, "")).toBe(false);
    expect(isOtherDaemonRun(undefined, runtimes, "daemon-b")).toBe(false);
    expect(isOtherDaemonRun({ runtime_id: "rt-9" }, runtimes, "daemon-b")).toBe(false);
  });

  it("finds the newest task whose reported workdir matches the path", () => {
    const tasks = [
      {
        id: "t-old",
        created_at: "2026-12-01T00:00:00Z",
        work_dir: "/srv/wt/M-1",
      },
      {
        id: "t-new",
        created_at: "2026-12-02T00:00:00Z",
        work_dir: "/srv/wt/M-1",
      },
      {
        id: "t-other",
        created_at: "2026-12-03T00:00:00Z",
        work_dir: "/srv/wt/M-2",
      },
    ] as unknown as AgentTask[];
    expect(taskForWorkdir(tasks, "/srv/wt/M-1")?.id).toBe("t-new");
    expect(taskForWorkdir(tasks, "/srv/wt/M-3")).toBeUndefined();
  });
});
