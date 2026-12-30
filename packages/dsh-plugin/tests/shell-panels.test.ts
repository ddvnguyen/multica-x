import { afterAll, afterEach, describe, expect, it, vi } from "vitest";
import type { DshClientContext, DshLayout } from "../src/dsh";
import { apply } from "../src/client/index";
import { resetIsland } from "../src/client/island";
import { selectShellPanel } from "../src/client/shell";
import { resetHostShell } from "../src/client/shell-runtime";
import { PANEL_OF_FAMILY } from "../src/client/panel-spaces";
import { startUnreadPoll } from "../src/client/unread-store";

/**
 * The shell binding `apply` installs (M-846 Slice A, M-197).
 *
 * The rail is two rows now, so the map must send every family to the row of the
 * space it lives in — including the siblings that do not have a row of their
 * own (Inbox, Skills) and Settings, which owns the Runtimes page. A map built
 * from `MULTICA_ENTRIES` alone covers only Issues and Agents and leaves the rail
 * highlight stale on everything else, which a test-local copy of the map cannot
 * catch. This file binds through `apply` so it exercises the shipped constant.
 */

afterEach(() => {
  resetHostShell();
});

// `apply` warms the island on a timer and starts the unread poller; the same
// teardown seat.test uses keeps neither alive past this file.
afterAll(async () => {
  startUnreadPoll()();
  const { promise, resolve } = Promise.withResolvers<void>();
  setTimeout(resolve, 250);
  await promise;
  resetIsland();
});

function fakeLayout() {
  let activePanelId: string | null = null;
  const selected: string[] = [];
  const listeners = new Set<() => void>();
  const layout: DshLayout = {
    panelInfo: {
      getSnapshot: () => ({ activePanelId }),
      subscribe(listener) {
        listeners.add(listener);
        return () => listeners.delete(listener);
      },
    },
    selectPanel(panelId) {
      activePanelId = panelId;
      selected.push(panelId ?? "");
      for (const listener of listeners) listener();
    },
    toggleSidebar() {},
  };
  return {
    layout,
    selected,
    setActive(panelId: string | null) {
      activePanelId = panelId;
    },
  };
}

function fakeContext(layout: DshLayout): { ctx: DshClientContext; injected: string[] } {
  const injected: string[] = [];
  const noop = () => () => {};
  const ctx = {
    slots: {
      inject(key: string, register: () => unknown) {
        injected.push(key);
        return register();
      },
      register() {
        return () => {};
      },
    },
    effect(fn: () => (() => void) | void) {
      return fn();
    },
    layout,
    sidebarRight: {
      mounted: { getSnapshot: () => null, subscribe: noop },
      toggleExpanded() {},
      isExpanded: () => false,
      hostPanel: noop,
      selectHostedSession: noop,
      openTab() {},
    },
    workspaces: {
      list: { getSnapshot: () => ({ items: [] }), subscribe: noop },
      create: async () => ({ workspaceId: "w-1", path: "", sessionIds: [] }),
    },
    sessions: {
      list: { getSnapshot: () => ({ byId: {} }), subscribe: noop },
      create: async () => "s-1",
    },
  } as unknown as DshClientContext;
  return { ctx, injected };
}

describe("shell rail map", () => {
  it("sends every family in a space to that space's row", () => {
    expect([...PANEL_OF_FAMILY.entries()].sort()).toEqual(
      [
        ["agents", "multica-team"],
        ["inbox", "multica"],
        ["issues", "multica"],
        ["settings", "multica-team"],
        ["skills", "multica-team"],
        ["threads", "multica"],
      ].sort(),
    );
  });

  it("selects the owning row after `apply`, for siblings without a row of their own", () => {
    const fake = fakeLayout();
    const { ctx } = fakeContext(fake.layout);

    apply(ctx);

    fake.setActive(null);
    selectShellPanel("inbox");
    expect(fake.selected).toEqual(["multica"]);

    fake.setActive(null);
    selectShellPanel("skills");
    expect(fake.selected).toEqual(["multica", "multica-team"]);

    fake.setActive(null);
    selectShellPanel("settings");
    expect(fake.selected).toEqual(["multica", "multica-team", "multica-team"]);
  });

  it("leaves the rail alone for a family that has no space yet", () => {
    const fake = fakeLayout();
    const { ctx } = fakeContext(fake.layout);

    apply(ctx);

    fake.setActive("multica");
    selectShellPanel("decisions");
    selectShellPanel("chat");
    expect(fake.selected).toEqual([]);
  });

  it("claims both rows on the sidebar bridge", () => {
    const fake = fakeLayout();
    const { ctx } = fakeContext(fake.layout);
    const claims: string[] = [];
    const sidebarRight = (ctx as unknown as { sidebarRight: Record<string, unknown> })
      .sidebarRight;
    sidebarRight.hostPanel = (panelId: string) => {
      claims.push(panelId);
      return () => {};
    };

    apply(ctx);

    expect(claims).toEqual(["multica", "multica-team"]);
    vi.restoreAllMocks();
  });
});
