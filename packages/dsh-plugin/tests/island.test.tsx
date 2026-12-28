import { act } from "react";
import { afterEach, describe, expect, it, vi } from "vitest";
import {
  attachIsland,
  detachIsland,
  isIslandAttached,
  isIslandMounted,
  islandHost,
  mountIsland,
  requestRailEntry,
  resetIsland,
  startIsland,
  unmountIsland,
} from "../src/client/island";
import { shadowStyles, shadowAppearanceCss } from "../src/client/popup-seat";
import { setThemeMode } from "../src/client/theme-mode";
import { BOARD_ROUTE, type IslandRoute } from "../src/client/navigation";
import { attachSeat } from "../src/client/seat";
import { useModalStore } from "../src/fork";
import { resetIslandConfig } from "../src/client/config";
import { configureHostShell, resetHostShell } from "../src/client/shell-runtime";
import type { SidebarRightLike } from "../src/client/shell-link";
import { zoomStore } from "../src/client/zoom-store";

// The agent list virtualizes its rows; jsdom has no scroll viewport, so render
// the complete row set while keeping the real list and detail components.
vi.mock("@tanstack/react-virtual", () => ({
  useVirtualizer: ({ count }: { count: number }) => ({
    getVirtualItems: () =>
      Array.from({ length: count }, (_, index) => ({
        index,
        key: index,
        start: index * 64,
        end: (index + 1) * 64,
        size: 64,
      })),
    getTotalSize: () => count * 64,
  }),
}));

/**
 * The island is a second React tree inside a shadow root, so these tests drive
 * it the way the shell does: mount into a host element and read the shadow DOM
 * back. The API is a stub in front of the `/multica` proxy path — the proxy's
 * own forwarding is covered in `proxy.test.ts`.
 */

const requests: string[] = [];
/** Each request with the headers it carried, for the workspace-slug contract. */
const calls: Array<{ url: string; headers: Record<string, string> }> = [];
const mounted: HTMLElement[] = [];

afterEach(() => {
  // The island owns listeners and a live WebSocket; leaving one mounted would
  // leak that work into the next test in this file. `resetIsland` also covers
  // the keep-alive host, which the seat tests create outside `mounted`.
  for (const host of mounted.splice(0)) unmountIsland(host);
  resetIsland();
  document.body.replaceChildren();
  requests.length = 0;
  calls.length = 0;
  // The host config is read once per page; these tests are many pages.
  resetIslandConfig();
  resetHostShell();
  vi.unstubAllGlobals();
});

/** Request headers, lower-cased: `Headers` normalizes names, an object does not. */
function headerRecord(init: RequestInit | undefined): Record<string, string> {
  const headers: Record<string, string> = {};
  new Headers(init?.headers).forEach((value, name) => {
    headers[name] = value;
  });
  return headers;
}

function json(body: unknown, status = 200): Response {
  return new Response(JSON.stringify(body), {
    status,
    headers: { "content-type": "application/json" },
  });
}

const WORKSPACE = {
  id: "ws-1",
  slug: "demo",
  name: "Demo",
  created_at: "2026-01-01T00:00:00Z",
  updated_at: "2026-01-01T00:00:00Z",
};

const ISSUE = {
  id: "11111111-1111-4111-8111-111111111111",
  workspace_id: "ws-1",
  number: 1,
  identifier: "MUL-1",
  title: "Fix the rail row",
  description: null,
  status: "todo",
  priority: "medium",
  assignee_type: null,
  assignee_id: null,
  creator_type: "member",
  creator_id: "user-1",
  parent_issue_id: null,
  project_id: null,
  position: 1000,
  stage: null,
  start_date: null,
  due_date: null,
  metadata: {},
  properties: {},
  created_at: "2026-01-01T00:00:00Z",
  updated_at: "2026-01-01T00:00:00Z",
};

const RUNTIME = {
  id: "runtime-1",
  workspace_id: "ws-1",
  daemon_id: "daemon-1",
  name: "Claude (ddv-server)",
  runtime_mode: "local",
  provider: "claude",
  launch_header: "",
  status: "online",
  device_info: "ddv-server · claude 1.0.0",
  metadata: {},
  owner_id: "user-1",
  visibility: "private",
  last_seen_at: "2026-01-01T00:00:00Z",
  created_at: "2026-01-01T00:00:00Z",
  updated_at: "2026-01-01T00:00:00Z",
};

const AGENT = {
  id: "agent-1",
  workspace_id: "ws-1",
  runtime_id: "runtime-1",
  name: "Test agent",
  description: "",
  instructions: "",
  avatar_url: null,
  runtime_mode: "local",
  runtime_config: {},
  custom_args: [],
  visibility: "workspace",
  permission_mode: "public_to",
  invocation_targets: [{ target_type: "workspace", target_id: null }],
  status: "idle",
  max_concurrent_tasks: 1,
  model: "",
  owner_id: "user-1",
  skills: [],
  created_at: "2026-01-01T00:00:00Z",
  updated_at: "2026-01-01T00:00:00Z",
  archived_at: null,
  archived_by: null,
};

function stubBackend(
  options: {
    workspaces?: unknown[];
    problem?: string | null;
    issues?: unknown[];
    agents?: unknown[];
    /** Host-configured slug; `""` is an unconfigured host. */
    workspaceSlug?: string;
    projects?: unknown[];
  } = {},
) {
  const handler = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = typeof input === "string" ? input : input.toString();
    requests.push(url);
    calls.push({ url, headers: headerRecord(init) });
    if (url.startsWith("/multica/config")) {
      return json({
        wsPath: "/multica/ws",
        // One workspace (M-173): the configured slug is the only source, so
        // the stub defaults to the workspace it serves.
        workspaceSlug: options.workspaceSlug ?? WORKSPACE.slug,
        problem: options.problem ?? null,
      });
    }
    if (url === "/multica/api/workspaces" || url.startsWith("/multica/api/workspaces?")) {
      return json(options.workspaces ?? [WORKSPACE]);
    }
    if (url.startsWith("/multica/api/projects")) {
      return json({ projects: options.projects ?? [] });
    }
    if (url.startsWith("/multica/api/me")) {
      return json({ id: "user-1", name: "Ada", email: "ada@example.test" });
    }
    // The shared screens use the authenticated workspace MOCT API.
    const moctApi = "/multica/api/workspaces/ws-1/moct";
    if (url.startsWith(`${moctApi}/status`)) {
      return json({ ok: true, schema: 8, reachable: true });
    }
    if (url.startsWith(`${moctApi}/team/v1/memory/usage`)) {
      return json({
        workspaceId: "multica:ws:ws-1",
        capTokens: 1200,
        injectLayerTokens: { min: 200, max: 4000 },
        homes: [
          { home: "team:demo", usedTokens: 640, records: 3, blockedPending: 1, largest: [] },
        ],
      });
    }
    // The record list the Memory tab opens on: one pending rule, which is what
    // a worker's write looks like before a human approves it.
    if (url.startsWith(`${moctApi}/team/v1/memory?`)) {
      return json({
        results: [
          {
            id: "mem_1",
            workspaceId: "multica:ws:ws-1",
            type: "rule",
            title: "Always run the package suite",
            body: "Run the package suite before pushing.",
            home: { kind: "expert", ref: "multica:agent:agent-1" },
            tags: [{ kind: "expert", ref: "multica:agent:agent-1" }],
            status: "pending",
            authorKind: "member",
            authorId: "multica:agent:agent-1",
            version: 1,
            tokens: 12,
            createdAt: "2026-10-27T10:00:00Z",
            updatedAt: "2026-10-27T10:00:00Z",
          },
        ],
        total: 1,
        nextCursor: null,
      });
    }
    if (url.startsWith(`${moctApi}/team/v1/memory/get`)) {
      return json({ records: [], missing: ["mem_1"] });
    }
    if (url.startsWith(`${moctApi}/team/v1/memory/mem_1/versions`)) {
      return json({ versions: [] });
    }
    if (url.startsWith("/multica/api/issues/table/groups")) {
      const issues = options.issues ?? [];
      return json({
        query_fingerprint: "fp",
        total: issues.length,
        groups:
          issues.length === 0
            ? []
            : [
                {
                  key: "todo",
                  value: { kind: "status", status: "todo" },
                  count: issues.length,
                },
              ],
        next_cursor: null,
      });
    }
    if (url.startsWith("/multica/api/issues/table/rows")) {
      const body = JSON.parse(String(init?.body ?? "{}")) as {
        group_key?: string | null;
      };
      const issues = options.issues ?? [];
      const rows = issues.map((issue) => ({ issue, direct_child_count: 0 }));
      return json({
        query_fingerprint: "fp",
        group_key: body.group_key ?? null,
        parent_id: null,
        total: rows.length,
        rows,
        branch_total: rows.length,
        next_cursor: null,
      });
    }
    if (url.startsWith("/multica/api/issues/table/facets")) {
      const issues = options.issues ?? [];
      return json({
        query_fingerprint: "fp",
        total: issues.length,
        facets: [
          { kind: "status", values: [{ key: "todo", count: issues.length }] },
        ],
      });
    }
    if (url.startsWith("/multica/api/issues/grouped")) {
      return json({
        groups: [
          {
            id: "none",
            assignee_type: null,
            assignee_id: null,
            issues: options.issues ?? [],
            total: (options.issues ?? []).length,
          },
        ],
      });
    }
    if (url.startsWith("/multica/api/issues")) {
      const single = options.issues?.length === 1 ? options.issues[0] : null;
      if (single !== null && !url.includes("/comments") && /issues\/[^/?]+$/.test(url.split("?")[0] ?? "")) {
        return json(single);
      }
      return json({ issues: options.issues ?? [], total: (options.issues ?? []).length, comments: [] });
    }
    if (
      url.startsWith("/multica/api/pins") ||
      url.startsWith("/multica/api/projects") ||
      url.startsWith("/multica/api/issue-statuses") ||
      url.startsWith("/multica/api/labels")
    ) {
      return json([]);
    }
    if (url.includes("/agents")) {
      return json(options.agents ?? []);
    }
    if (url.includes("assignee-frequency") || url.includes("/members")) {
      return json([]);
    }
    if (url.includes("/api/runtimes")) {
      return json([RUNTIME]);
    }
    // Object-shaped singletons the board reads on mount.
    if (url.startsWith("/multica/api/config") || url.startsWith("/multica/api/onboarding")) {
      return json({});
    }
    // Everything else the fork reads on mount is a list; an empty list is the
    // shape those queries parse, so one entry keeps the page rendering instead
    // of tripping over a `{}` that no `.map` accepts.
    return json([]);
  });
  vi.stubGlobal("fetch", handler);
  return handler;
}

function hostElement(): HTMLElement {
  const host = document.createElement("div");
  document.body.append(host);
  mounted.push(host);
  return host;
}

/** A right-sidebar face with only the members the preview and toggle read. */
function sidebarRight(): SidebarRightLike {
  return {
    mounted: { getSnapshot: () => undefined, subscribe: () => () => {} },
    toggleExpanded: () => {},
    isExpanded: () => false,
    hostPanel: () => () => {},
    selectHostedSession: () => () => {},
    openTab: () => {},
  };
}

/**
 * The bridge `apply` normally installs. `sidePreviewKind` is the host fact under
 * test: `null` stands for a dsh build without the plugin tab registry.
 */
function installShell({ sidePreviewKind }: { sidePreviewKind: string | null }) {
  configureHostShell({
    sidebarRight: sidebarRight(),
    workspaces: null,
    sessions: null,
    panelInfo: null,
    daemonId: "",
    sidePreviewKind,
  });
}

/** A `main` cell: an empty element the shell hands the island. */
function seatElement(): HTMLElement {
  const seat = document.createElement("div");
  document.body.append(seat);
  return seat;
}

/**
 * The island's portal container, wherever the seat currently keeps it.
 *
 * It lives in a seat outside the panel — and each seat hides it in its own
 * shadow root, which a document selector cannot see through.
 */
function portalHostElement(): HTMLElement | null {
  for (const seat of document.querySelectorAll<HTMLElement>("[data-multica-popup-seat]")) {
    const portals = seat.shadowRoot?.querySelector<HTMLElement>("[data-multica-portals]");
    if (portals !== null && portals !== undefined) return portals;
  }
  return null;
}

function configRequests(): string[] {
  return requests.filter((url) => url.startsWith("/multica/config"));
}

/** The dialog the modal store opened, wherever the seat keeps it. */
function dialogElement(): Element | null {
  return portalHostElement()?.querySelector("[role='dialog']") ?? null;
}

async function settle(assertion: () => void, timeoutMs = 3000): Promise<void> {
  const deadline = Date.now() + timeoutMs;
  while (Date.now() < deadline) {
    try {
      assertion();
      return;
    } catch {
      await act(async () => {
        await new Promise((resolve) => setTimeout(resolve, 20));
      });
    }
  }
  assertion();
}

describe("shadowStyles", () => {
  it("retargets the fork's :root tokens at the shadow host", () => {
    expect(shadowStyles(':root { --background: red; }\n.foo:rootbar { color: red }')).toBe(
      ':host { --background: red; }\n.foo:rootbar { color: red }',
    );
  });
});

describe("mountIsland", () => {
  it("renders the fork's board inside its own shadow root", async () => {
    stubBackend();
    const host = hostElement();
    act(() => mountIsland(host));

    const shadow = host.shadowRoot;
    expect(shadow).not.toBeNull();
    expect(shadow?.querySelector("style[data-multica-styles]")).not.toBeNull();
    expect(shadow?.querySelector("[data-multica-root]")).not.toBeNull();
    // No pages and no popups: overlays render in the seat, outside this shadow
    // root, or Base UI cannot tell an outside press from an inside one.
    expect(shadow?.querySelector("[data-multica-portals]")).toBeNull();
    expect(portalHostElement()).not.toBeNull();

    // Styles are shadow-local: the document itself carries no island sheet.
    expect(document.querySelector("style[data-multica-styles]")).toBeNull();

    await settle(() => {
      expect(host.shadowRoot?.textContent ?? "").not.toContain("Connecting to Multica");
      expect(host.shadowRoot?.textContent ?? "").not.toContain("did not start");
    });

    // The workspace resolved from the stub backend and the board mounted under
    // the panel's own chrome: a page header plus the view's own filter row.
    await settle(() => {
      const text = host.shadowRoot?.textContent ?? "";
      expect(text).toContain("Issues");
    });
    expect(requests.some((url) => url.startsWith("/multica/api/workspaces"))).toBe(true);
  });

  // M-846 Slice A: the families each space owns live in the upstream side
  // panel, mounted verbatim in the island's left column — not in a custom
  // strip under the tab bar. The board's space is Work, so the column shows
  // the upstream Work panel (sections head, inbox head, views tree).
  it("mounts the upstream Work panel beside the board", async () => {
    stubBackend();
    const host = hostElement();
    act(() => mountIsland(host));

    await settle(() => {
      expect(host.shadowRoot?.textContent ?? "").toContain("Issues");
    });
    await settle(() => {
      expect(
        host.shadowRoot?.querySelector("[data-island-space-panel='work']"),
      ).not.toBeNull();
    });
    // No second strip under the tab bar: the custom sub-nav is gone.
    expect(host.shadowRoot?.querySelector("[data-space-subnav]")).toBeNull();
  });

  // Spaces without an upstream panel (Chat, Decisions, Settings) render the
  // page alone: no column, no strip.
  it("renders no side panel on a space without one", async () => {
    stubBackend();
    const host = hostElement();
    act(() => mountIsland(host, { initialRoute: { view: "chat" } }));

    await settle(() => {
      expect(host.shadowRoot?.textContent ?? "").not.toContain("Connecting to Multica");
    });
    expect(host.shadowRoot?.querySelector("[data-island-space-panel]")).toBeNull();
    expect(host.shadowRoot?.querySelector("[data-space-subnav]")).toBeNull();
  });

  // Every page load used to open with a burst of 400s: the pages and the
  // unread reporter queried from their own effects, before the gate's effect
  // had told the API client which workspace it speaks as (M-198).
  it("stamps every workspace-scoped request with the slug from the first frame", async () => {
    stubBackend();
    const host = hostElement();
    act(() => mountIsland(host));

    await settle(() => {
      expect(host.shadowRoot?.textContent ?? "").toContain("Issues");
    });

    // Reads that legitimately carry no slug: the caller's identity, the
    // workspace list that resolves the slug, and `/api/config`, a public route
    // outside the workspace middleware (`server/cmd/server/router.go:1527`).
    // Everything else the panel asks for is scoped by the slug, and the server
    // answers 400 without it.
    const scoped = calls.filter(
      (call) =>
        call.url.startsWith("/multica/api/") &&
        !call.url.startsWith("/multica/api/workspaces") &&
        !call.url.startsWith("/multica/api/me") &&
        !call.url.startsWith("/multica/api/config"),
    );
    expect(scoped.length).toBeGreaterThan(0);
    expect(
      scoped
        .filter((call) => call.headers["x-workspace-slug"] === undefined)
        .map((call) => call.url),
    ).toEqual([]);
  });

  it("renders one issue from the backend inside the panel", async () => {
    stubBackend({ issues: [ISSUE] });
    const host = hostElement();
    act(() => mountIsland(host, { initialRoute: { view: "issue", issueId: ISSUE.identifier } }));

    await settle(() => {
      const text = host.shadowRoot?.textContent ?? "";
      expect(text).toContain(ISSUE.identifier);
      expect(text).toContain(ISSUE.title);
    });
    expect(requests.some((url) => url.includes("issues"))).toBe(true);
    // CI note: settle() polls real renders; under parallel-suite load this
    // case can exceed vitest's 5s default. Neighbouring cases already use 20s.
  }, 20000);

  // CI note: settle() polls real renders; under parallel-suite load on CI one
  // pass can exceed vitest's 5s default (timed out 1/3 PR runs). 20s is
  // wall-clock only, no behavior change.
  it("keeps an agent route when its in-panel settings entry updates the view query", async () => {
    stubBackend({ agents: [AGENT] });
    const host = hostElement();
    act(() =>
      mountIsland(host, {
        initialRoute: { view: "agents" },
      }),
    );

    await settle(() => {
      expect(host.shadowRoot?.textContent ?? "").toContain(AGENT.name);
    });

    const agentName = [...(host.shadowRoot?.querySelectorAll("span") ?? [])].find(
      (span) => span.textContent?.trim() === AGENT.name,
    );
    expect(agentName).toBeDefined();
    act(() => agentName?.dispatchEvent(new MouseEvent("click", { bubbles: true, button: 0 })));

    await settle(() => {
      expect(host.shadowRoot?.textContent ?? "").toContain("Assign work");
    });

    // v0.8.1 replaced the agent page's tab strip with the properties panel, so
    // the settings entry is the panel's "All settings" row; it must still route
    // through `?view=` so the island's own tab URL keeps up.
    const settingsEntry = [...(host.shadowRoot?.querySelectorAll<HTMLButtonElement>("button") ?? [])].find(
      (button) => button.textContent?.trim() === "All settings",
    );
    expect(settingsEntry).toBeDefined();
    act(() => settingsEntry?.click());

    await settle(() => {
      const persisted = localStorage.getItem("multica.dsh.tabs.v1.demo");
      expect(persisted).not.toBeNull();
      const state = JSON.parse(persisted ?? "{}").state as {
        tabs: Array<{ id: string; url: string }>;
        activeId: string;
      };
      const active = state.tabs.find((tab) => tab.id === state.activeId);
      expect(active?.url).toBe(`/demo/agents/${AGENT.id}?view=general`);
    });
  }, 20000);

  // M-1027: the island now reports `hasAppShell` (PageChromeProvider), so the
  // inbox page no longer draws its own list column (`archiveSplit` is false) and
  // the duplicate inbox list disappears — the list lives only in the Work panel.
  // Side-panel resize/collapse is intentionally deferred (needs AppShell in the
  // island), so the page no longer carries a `list-column`/resize edge here.
  it("shows the inbox list only in the Work panel, not a duplicate in the page", async () => {
    stubBackend();
    const host = hostElement();
    act(() => mountIsland(host, { initialRoute: { view: "inbox" } }));

    await settle(() => {
      expect(host.shadowRoot?.textContent ?? "").toContain("Inbox");
    });
    const shadow = host.shadowRoot!;
    // The page must not render its own list column (that was the duplicate).
    expect(shadow.querySelector("[data-slot='list-column']")).toBeNull();
    // The island's Work panel carries the list; no page-level resize edge.
    expect(shadow.querySelector("[data-slot='space-panel-resize']")).toBeNull();
    // The shell shares this origin, so the island must not write the bare key.
    expect(localStorage.getItem("list_column_width")).toBeNull();
  });

  it("draws no Work panel on the compact inbox route", async () => {
    const realMatchMedia = window.matchMedia;
    const realInnerWidth = window.innerWidth;
    const width = 500;
    const queries = new Set<{ query: string; listeners: Set<(e: MediaQueryListEvent) => void> }>();
    window.matchMedia = ((query: string) => {
      const entry = { query, listeners: new Set<(e: MediaQueryListEvent) => void>() };
      queries.add(entry);
      return {
        get matches() {
          const min = /min-width:\s*(\d+)px/.exec(query);
          const max = /max-width:\s*(\d+)px/.exec(query);
          if (min && width < Number(min[1])) return false;
          if (max && width > Number(max[1])) return false;
          return true;
        },
        media: query,
        onchange: null,
        addListener: () => {},
        removeListener: () => {},
        addEventListener: (_: string, l: (e: MediaQueryListEvent) => void) => entry.listeners.add(l),
        removeEventListener: (_: string, l: (e: MediaQueryListEvent) => void) => entry.listeners.delete(l),
        dispatchEvent: () => false,
      } as unknown as MediaQueryList;
    }) as typeof window.matchMedia;
    Object.defineProperty(window, "innerWidth", { configurable: true, value: width, writable: true });

    stubBackend();
    const host = hostElement();
    act(() => mountIsland(host, { initialRoute: { view: "inbox" } }));

    await settle(() => {
      expect(host.shadowRoot?.textContent ?? "").toContain("Inbox");
    });
    // On compact, the island must not draw the Work panel on the inbox route.
    expect(host.shadowRoot?.querySelector("[data-island-space-panel]")).toBeNull();

    window.matchMedia = realMatchMedia;
    Object.defineProperty(window, "innerWidth", { configurable: true, value: realInnerWidth, writable: true });
  });

  // M-330 gave MMX one open mode while the side preview had nowhere to go;
  // M-336 corrected that. Both modes are on offer again, and `Side preview`
  // always has an implementation — the host's column, or the fork's peek below.
  // M-920 adds the view-agnostic Dialog, so the island offers three modes.
  it("offers both open modes in Preferences", async () => {
    stubBackend();
    const host = hostElement();
    act(() =>
      mountIsland(host, { initialRoute: { view: "settings", query: "tab=preferences" } }),
    );

    const openModes = () =>
      [
        ...(host.shadowRoot?.querySelectorAll<HTMLButtonElement>(
          "[role='group'][aria-label='Clicking a card or row opens'] button",
        ) ?? []),
      ].map((button) => button.textContent?.trim());

    await settle(() => {
      expect(openModes()).toEqual(["New tab", "Side preview", "Dialog"]);
    });
  });

  // With dsh's tab seam the column is the preview, so nothing floats beside it:
  // the issue surface mounts the fork's peek host by default, and a second
  // preview of the same issue inside the MMX column is what the Owner rejected
  // (M-313). The host opener is what keeps it out of the shadow root.
  it("mounts no peek host when the host owns the column", async () => {
    installShell({ sidePreviewKind: "multica-issue" });
    stubBackend({ issues: [ISSUE] });
    const host = hostElement();
    act(() => mountIsland(host, { initialRoute: { view: "issue", issueId: ISSUE.identifier } }));

    await settle(() => {
      expect(host.shadowRoot?.textContent ?? "").toContain(ISSUE.title);
    });
    expect(host.shadowRoot?.querySelector("[data-issue-peek-host]")).toBeNull();
  });

  // On a dsh too old to publish the seam there is no column to open, so the
  // fork's floating peek is the preview (M-336, Owner decision 4).
  it("falls back to the floating peek without the tab seam", async () => {
    installShell({ sidePreviewKind: null });
    stubBackend({ issues: [ISSUE] });
    const host = hostElement();
    act(() => mountIsland(host, { initialRoute: { view: "issue", issueId: ISSUE.identifier } }));

    await settle(() => {
      expect(host.shadowRoot?.querySelector("[data-issue-peek-host]")).not.toBeNull();
    });
  });

  // M-360: the issue detail's resizable split (and every other
  // `react-resizable-panels` page — object pages, the agent builder) saves its
  // layout through `useDefaultLayout`, which defaults to bare `localStorage`
  // keys on the origin the shell shares. The island supplies its namespaced
  // store, so a saved layout is read back from there and the bare key stays
  // untouched.
  it("keeps the issue detail split layout in the island's store", async () => {
    localStorage.clear();
    // A saved layout with the sidebar collapsed at 0%: honoring it is visible
    // as the sidebar panel's flex growth, which is unset without a layout.
    localStorage.setItem(
      "multica.dsh.react-resizable-panels:multica_issue_detail_layout",
      JSON.stringify({ content: 70, sidebar: 0 }),
    );
    stubBackend({ issues: [ISSUE] });
    const host = hostElement();
    act(() => mountIsland(host, { initialRoute: { view: "issue", issueId: ISSUE.identifier } }));

    await settle(() => {
      expect(host.shadowRoot?.querySelector('[data-testid="sidebar"]')).not.toBeNull();
    });
    const sidebar = host.shadowRoot?.querySelector<HTMLElement>('[data-testid="sidebar"]');
    expect(sidebar).not.toBeNull();
    expect(sidebar?.style.flexGrow).toBe("0");
    // The shell shares this origin, so the island must not read or write the
    // bare key the web layout uses.
    expect(localStorage.getItem("react-resizable-panels:multica_issue_detail_layout")).toBeNull();

    // A layout change commits to the island's store, still not the bare key.
    const separator = host.shadowRoot?.querySelector<HTMLElement>('[role="separator"]');
    expect(separator).not.toBeNull();
    await act(async () => {
      separator!.focus();
      separator!.dispatchEvent(
        new KeyboardEvent("keydown", { key: "ArrowRight", bubbles: true }),
      );
      await new Promise((resolve) => setTimeout(resolve, 200));
    });
    await settle(() => {
      expect(
        localStorage.getItem("multica.dsh.react-resizable-panels:multica_issue_detail_layout"),
      ).not.toBeNull();
    });
    expect(localStorage.getItem("react-resizable-panels:multica_issue_detail_layout")).toBeNull();
    localStorage.clear();
  });

  // One row per rail entry: the island has to render each of the five views on
  // its own, inside the same shadow root, with nothing page-level in the shell.
  const entries: Array<{ entry: string; route: IslandRoute; text: string }> = [
    { entry: "issues", route: BOARD_ROUTE, text: "Issues" },
    { entry: "agents", route: { view: "agents" }, text: "Agents" },
    { entry: "skills", route: { view: "skills" }, text: "Skills" },
    { entry: "inbox", route: { view: "inbox" }, text: "Inbox" },
    { entry: "chat", route: { view: "chat" }, text: "Chat" },
    { entry: "settings", route: { view: "settings" }, text: "Settings" },
  ];

  for (const { entry, route, text } of entries) {
    it(`opens the ${entry} entry inside the shadow root`, async () => {
      stubBackend();
      const host = hostElement();
      act(() => mountIsland(host, { initialRoute: route }));

      await settle(() => {
        const rendered = host.shadowRoot?.textContent ?? "";
        expect(rendered).toContain(text);
        expect(rendered).not.toContain("Connecting to Multica");
        expect(rendered).not.toContain("did not start");
      });

      // Native rendering only: no iframe anywhere in the document, and the
      // island's sheet stays inside its own shadow root.
      expect(host.shadowRoot?.querySelector("iframe")).toBeNull();
      expect(document.querySelectorAll("iframe")).toHaveLength(0);
      expect(host.shadowRoot?.querySelector("style[data-multica-styles]")).not.toBeNull();
      expect(document.querySelector("style[data-multica-styles]")).toBeNull();
    });
  }

  // M-1165: the Work panel's project rows push `/<slug>/projects/<id>`, which
  // the island used to refuse. The click must now open that project's issues,
  // keep the Work panel beside them, and never read the old picker's stored
  // scope.
  it("opens a sidebar project as that project's issues", async () => {
    const PROJECT = {
      id: "project-1",
      workspace_id: "ws-1",
      title: "Launch plan",
      description: "",
      status: "in_progress",
      icon: null,
      color: "#6b7280",
      lead_type: null,
      lead_id: null,
      issue_count: 1,
      done_count: 0,
      visibility: "workspace",
      archived_at: null,
      created_at: "2026-01-01T00:00:00Z",
      updated_at: "2026-01-01T00:00:00Z",
    };
    // A scope the removed header picker persisted: it must have no effect.
    localStorage.setItem("multica.dsh.project.v1.demo", "project-old");
    localStorage.setItem("multica.dsh.project.v1", "project-old");
    const backend = stubBackend({
      projects: [PROJECT],
      issues: [{ ...ISSUE, project_id: PROJECT.id }],
    });
    const host = hostElement();
    act(() =>
      mountIsland(host, {
        initialRoute: { view: "project", projectId: PROJECT.id },
      }),
    );

    await settle(() => {
      const text = host.shadowRoot?.textContent ?? "";
      expect(text).toContain(ISSUE.title);
      expect(text).not.toContain("Connecting to Multica");
    });
    expect(host.shadowRoot?.querySelector("[data-island-space-panel='work']")).not.toBeNull();
    expect(host.shadowRoot?.querySelector("[data-project-picker]")).toBeNull();
    // The issue query the page sent is scoped to the clicked project, never to
    // the old stored scope.
    const rowBodies = backend.mock.calls
      .filter(([input]) => String(input).includes("/issues/table/rows"))
      .map(([, init]) => String(init?.body ?? "{}"));
    expect(rowBodies.some((body) => body.includes(`"project_id":"${PROJECT.id}"`))).toBe(true);
    expect(rowBodies.some((body) => body.includes("project-old"))).toBe(false);
    localStorage.clear();
  }, 20000);

  // M-349: the Runtimes settings tab lists the workspace's machines, and a
  // row click pushes `/<slug>/runtimes/<machine>` — which the island used to
  // refuse, so the row did nothing. The click must open the fork's detail.
  it("opens the runtime detail when a Runtimes row is clicked", async () => {
    stubBackend();
    const host = hostElement();
    act(() =>
      mountIsland(host, {
        initialRoute: { view: "settings", query: "tab=runtimes" },
      }),
    );

    await settle(() => {
      expect(host.shadowRoot?.textContent ?? "").toContain("ddv-server");
    });

    const row = [...(host.shadowRoot?.querySelectorAll("[data-row-id]") ?? [])].find(
      (el) => (el.textContent ?? "").includes("ddv-server"),
    );
    expect(row).toBeDefined();
    act(() => {
      row?.dispatchEvent(new MouseEvent("click", { bubbles: true, button: 0 }));
    });

    await settle(() => {
      const persisted = localStorage.getItem("multica.dsh.tabs.v1.demo");
      expect(persisted).not.toBeNull();
      const state = JSON.parse(persisted ?? "{}").state as {
        tabs: Array<{ id: string; url: string }>;
        activeId: string;
      };
      const active = state.tabs.find((tab) => tab.id === state.activeId);
      // The machine id is daemon-scoped (`local:<daemon-id>`): the row links by
      // machine, not by runtime, and the id survives the URL encoding.
      expect(active?.url).toBe("/demo/runtimes/local%3Adaemon-1");
    });

    // And the fork's detail page is what the tab shows: the machine title in
    // the identity block, not the list again.
    await settle(() => {
      const text = host.shadowRoot?.textContent ?? "";
      expect(text).not.toContain("Connecting to Multica");
      expect(
        host.shadowRoot?.querySelector("[data-island-page-root]")?.textContent ?? "",
      ).toContain("ddv-server");
    });
  });

  it("opens settings with the MOCT group and without the surfaces this panel hides", async () => {
    stubBackend();
    const host = hostElement();
    act(() => mountIsland(host, { initialRoute: { view: "settings" } }));

    await settle(() => {
      expect(host.shadowRoot?.textContent ?? "").toContain("MOCT");
    });

    const labels = [...(host.shadowRoot?.querySelectorAll("nav a") ?? [])].map((link) =>
      (link.textContent ?? "").trim(),
    );
    // The group this shell adds, in the second sidebar's own group chrome.
    expect(labels).toEqual(expect.arrayContaining(["Memory", "Connection"]));
    // Kept pages stay where the fork put them.
    expect(labels).toEqual(
      expect.arrayContaining(["Profile", "Preferences", "Shared MCP tools"]),
    );
    for (const hidden of [
      "Billing",
      "Code",
      "Messaging",
      "Plugins",
      "Connected apps",
      "Keyboard shortcuts",
    ]) {
      expect(labels).not.toContain(hidden);
    }
  });

  it("renders Preferences without the error boundary, with the panel zoom row", async () => {
    stubBackend();
    const host = hostElement();
    act(() =>
      mountIsland(host, {
        initialRoute: { view: "settings", query: "tab=preferences" },
      }),
    );

    // Before M-154 this page threw: `useLocaleAdapter` had no provider, so the
    // whole tab rendered as the boundary's fallback.
    await settle(() => {
      const text = host.shadowRoot?.textContent ?? "";
      expect(text).toContain("Panel zoom");
      expect(text).toContain("Scales this panel");
      expect(text).not.toContain("Something went wrong displaying this section");
    });
  });

  it("scales the panel surface from the zoom store, without a reload", async () => {
    stubBackend();
    const host = hostElement();
    act(() => mountIsland(host, { initialRoute: BOARD_ROUTE }));

    const surface = () =>
      host.shadowRoot?.querySelector<HTMLElement>("[data-panel-zoom]") ?? null;

    await settle(() => {
      expect(surface()?.dataset.panelZoom).toBe("100");
    });

    act(() => zoomStore.set(125));
    expect(surface()?.dataset.panelZoom).toBe("125");

    // Leave the shared store as the next test expects it.
    act(() => zoomStore.set(100));
  });

  it("reads the memory plane on the MOCT page and nowhere else", async () => {
    stubBackend();
    const host = hostElement();
    act(() =>
      mountIsland(host, {
        initialRoute: { view: "settings", query: "tab=moct-memory" },
      }),
    );

    await settle(() => {
      const text = host.shadowRoot?.textContent ?? "";
      expect(text).toContain("Reachable");
      expect(text).toContain("1200 tokens");
      expect(text).toContain("640 tokens · 3 records");
      expect(text).toContain("1 waiting for approval");
      // ... and the records themselves, which is what S2-D added: the page
      // opens on the whole memory, every status moct stores.
      expect(text).toContain("Always run the package suite");
      expect(text).toContain("1 of 1 records");
    });
    const moctApi = "/multica/api/workspaces/ws-1/moct";
    expect(requests).toContain(`${moctApi}/status`);
    expect(requests).toContain(`${moctApi}/team/v1/memory/usage`);
    const list = requests.find((url) => url.startsWith(`${moctApi}/team/v1/memory?`));
    expect(new URLSearchParams(list?.split("?")[1] ?? "").get("status")).toBe("all");
  });

  it("does not touch the memory plane from another page", async () => {
    stubBackend();
    const host = hostElement();
    act(() => mountIsland(host, { initialRoute: BOARD_ROUTE }));

    await settle(() => {
      expect(host.shadowRoot?.textContent ?? "").toContain("Issues");
    });
    expect(requests.some((url) => url.includes("/moct/team/v1/memory"))).toBe(false);
  });

  it("explains a host that is not configured instead of rendering an empty page", async () => {
    stubBackend({ problem: "token is not set" });
    const host = hostElement();
    act(() => mountIsland(host));

    await settle(() => {
      const text = host.shadowRoot?.textContent ?? "";
      expect(text).toContain("Multica is not configured");
      expect(text).toContain("token is not set");
    });
  });

  it("reports a token that cannot see a workspace", async () => {
    stubBackend({ workspaces: [] });
    const host = hostElement();
    act(() => mountIsland(host));

    await settle(() => {
      expect(host.shadowRoot?.textContent ?? "").toContain("No Multica workspace");
    });
  });

  // M-1035: the workspace switcher makes a host slug a starting preference.
  // A configured slug the token cannot read falls back to the first readable
  // workspace, and the switcher names it in the header.
  it("falls back to the first readable workspace when the configured slug is unreadable", async () => {
    stubBackend({
      workspaceSlug: "missing",
      workspaces: [
        WORKSPACE,
        { ...WORKSPACE, id: "ws-2", slug: "other", name: "Other" },
      ],
    });
    const host = hostElement();
    act(() => mountIsland(host));

    await settle(() => {
      const text = host.shadowRoot?.textContent ?? "";
      expect(text).toContain("Issues");
      expect(text).toContain("Demo");
      expect(host.shadowRoot?.querySelector("[data-workspace-switcher]")).not.toBeNull();
    });
  });

  it("restores a remembered workspace and scopes requests to its slug", async () => {
    stubBackend({
      workspaces: [
        WORKSPACE,
        { ...WORKSPACE, id: "ws-2", slug: "other", name: "Other" },
      ],
    });
    localStorage.setItem("multica.dsh.workspace.v1", "other");
    const host = hostElement();
    try {
      act(() => mountIsland(host));
      await settle(() => {
        const text = host.shadowRoot?.textContent ?? "";
        expect(text).toContain("Issues");
        expect(text).toContain("Other");
      });
      expect(host.shadowRoot?.querySelector("[data-workspace-switcher]")).toHaveTextContent("Other");
      const scoped = calls.filter(
        (call) =>
          call.url.startsWith("/multica/api/") &&
          !call.url.startsWith("/multica/api/workspaces") &&
          !call.url.startsWith("/multica/api/me") &&
          !call.url.startsWith("/multica/api/config"),
      );
      expect(scoped.length).toBeGreaterThan(0);
      expect(
        scoped
          .filter(
            (call) =>
              call.headers["x-workspace-slug"] !== "other" &&
              call.headers["x-workspace-id"] !== "ws-2",
          )
          .map((call) => [call.url, call.headers["x-workspace-slug"], call.headers["x-workspace-id"]]),
      ).toEqual([]);
    } finally {
      localStorage.removeItem("multica.dsh.workspace.v1");
    }
  });

  it("detaches the island when the rail moves away, without tearing it down", async () => {
    stubBackend();
    const seat = seatElement();

    act(() => attachSeat(seat, BOARD_ROUTE));
    const host = islandHost();
    expect(host).not.toBeNull();
    expect(host?.parentElement).toBe(seat);
    await settle(() => {
      expect(host?.shadowRoot?.textContent ?? "").toContain("Issues");
    });
    const configCalls = configRequests();

    // The shell detaches the ref before it removes the node, so the sweep runs a
    // microtask later — after the commit — and only for a node that really left.
    await act(async () => {
      seat.remove();
      attachSeat(null, BOARD_ROUTE);
    });

    // Out of the document, still built: the tree, the query cache and the
    // socket are exactly what the next click reuses instead of paying again.
    expect(isIslandAttached()).toBe(false);
    expect(host?.isConnected).toBe(false);
    expect(isIslandMounted(host as HTMLElement)).toBe(true);
    expect(configRequests()).toHaveLength(configCalls.length);
    expect(host?.shadowRoot?.querySelector("[data-multica-root]")).not.toBeNull();
  });

  it("moves the same island into the next seat and opens that entry", async () => {
    stubBackend();
    const issues = seatElement();
    const agents = seatElement();

    act(() => attachSeat(issues, BOARD_ROUTE));
    await settle(() => {
      expect(islandHost()?.shadowRoot?.textContent ?? "").toContain("Issues");
    });
    const host = islandHost() as HTMLElement;
    const configCalls = configRequests();

    await act(async () => {
      // Moving rows is a rail click before it is a mount (M-552).
      requestRailEntry({ view: "agents" });
      issues.remove();
      attachSeat(null, BOARD_ROUTE);
      attachSeat(agents, { view: "agents" });
    });

    // Same host element, same React root: the panel moved rather than rebuilt.
    expect(islandHost()).toBe(host);
    expect(host.parentElement).toBe(agents);
    expect(host.isConnected).toBe(true);
    expect(configRequests()).toHaveLength(configCalls.length);
    await settle(() => {
      const text = host.shadowRoot?.textContent ?? "";
      expect(text).toContain("Agents");
      expect(text).not.toContain("Connecting to Multica");
    });
  });

  it("keeps a seat attached across a re-render", async () => {
    stubBackend();
    const seat = seatElement();

    act(() => {
      attachSeat(seat, BOARD_ROUTE);
      // A re-render detaches and re-attaches the same node; the node never left
      // the document, so nothing may be torn down.
      attachSeat(null, BOARD_ROUTE);
      attachSeat(seat, BOARD_ROUTE);
    });
    await act(async () => {});
    expect(isIslandAttached()).toBe(true);
    expect(islandHost()?.parentElement).toBe(seat);
  });

  it("presses outside once on detach, and only when something is open", async () => {
    stubBackend();
    const seat = seatElement();
    act(() => attachSeat(seat, BOARD_ROUTE));
    const host = islandHost() as HTMLElement;
    const portals = portalHostElement();
    expect(portals).not.toBeNull();
    // The portal container is not in the panel: it renders into the seat, which
    // is what makes a detach lose it unless the press below happens.
    expect(host.shadowRoot?.querySelector("[data-multica-portals]")).toBeNull();

    const presses: string[] = [];
    const record = (event: Event): void => {
      presses.push(event.type);
    };
    document.body.addEventListener("pointerdown", record);

    // Nothing portalled: a detach must not reach the shell's own dismiss layers.
    await act(async () => {
      seat.remove();
      attachSeat(null, BOARD_ROUTE);
    });
    expect(presses).toEqual([]);

    // A popup is not a child of the panel, so leaving would leave it on screen
    // over the next panel; the synthetic outside press is what closes it.
    act(() => attachSeat(seat, BOARD_ROUTE));
    act(() => portals?.appendChild(document.createElement("div")));
    await act(async () => {
      seat.remove();
      attachSeat(null, BOARD_ROUTE);
    });
    expect(presses).toEqual(["pointerdown"]);
    document.body.removeEventListener("pointerdown", record);
  });

  it("is idempotent per host and tears down cleanly", async () => {
    stubBackend();
    const host = hostElement();
    act(() => mountIsland(host));
    expect(isIslandMounted(host)).toBe(true);
    act(() => mountIsland(host));
    expect(host.shadowRoot?.querySelectorAll("[data-multica-root]")).toHaveLength(1);

    act(() => unmountIsland(host));
    expect(isIslandMounted(host)).toBe(false);
    expect(host.shadowRoot?.childNodes.length).toBe(0);
  });

  it("builds one island for the page and hands it to every seat", async () => {
    stubBackend();
    const first = seatElement();
    const second = seatElement();

    act(() => attachSeat(first, BOARD_ROUTE));
    const host = islandHost();
    act(() => attachSeat(second, { view: "inbox" }));
    expect(islandHost()).toBe(host);
    expect(host?.parentElement).toBe(second);
    // One config read for the whole page, however many seats come and go.
    expect(configRequests()).toHaveLength(1);
  });
});

describe("popup seat", () => {
  function overlayLayer(): HTMLElement {
    const layer = document.createElement("div");
    layer.dataset.shellOverlay = "";
    document.body.append(layer);
    return layer;
  }

  it("seats the island's portals in the shell's overlay layer", async () => {
    stubBackend();
    const layer = overlayLayer();
    const host = hostElement();
    act(() => mountIsland(host));

    const seat = layer.querySelector<HTMLElement>("[data-multica-popup-seat]");
    expect(seat).not.toBeNull();
    // Zero-size, inert, above the app layer: the shell's own overlay-layer
    // pattern, so the seat itself blocks nothing and steals no clicks.
    expect(seat?.style.position).toBe("absolute");
    expect(seat?.style.width).toBe("0px");
    expect(seat?.style.height).toBe("0px");
    expect(seat?.style.zIndex).toBe("60");
    expect(seat?.style.pointerEvents).toBe("none");

    // The portal container lives inside the seat's shadow root — outside the
    // panel's stacking context, still under the island's stylesheet.
    const seatShadow = seat?.shadowRoot;
    expect(seatShadow?.querySelector("style[data-multica-styles]")).not.toBeNull();
    const portalHost = seatShadow?.querySelector("[data-multica-portals]");
    expect(portalHost).not.toBeNull();
    expect(portalHost?.parentNode).toBe(seatShadow);

    // One portal seat: the panel's own shadow root keeps the page, not the
    // popups — popups must not render below the shell's overlay layer again.
    expect(host.shadowRoot?.querySelector("[data-multica-portals]")).toBeNull();

    await settle(() => {
      expect(host.shadowRoot?.textContent ?? "").toContain("Issues");
    });
  });

  it("follows the shell's theme on the seat", async () => {
    stubBackend();
    const layer = overlayLayer();
    const host = hostElement();
    act(() => mountIsland(host));

    const portalHost = layer
      .querySelector("[data-multica-popup-seat]")
      ?.shadowRoot?.querySelector("[data-multica-portals]");
    expect(portalHost?.classList.contains("dark")).toBe(false);

    act(() => {
      document.documentElement.classList.add("dark");
    });
    const { promise, resolve } = Promise.withResolvers<void>();
    setTimeout(resolve, 20);
    await promise;
    expect(portalHost?.classList.contains("dark")).toBe(true);
    act(() => {
      document.documentElement.classList.remove("dark");
    });
  });

  it("removes the seat from the shell's layer on unmount", async () => {
    stubBackend();
    const layer = overlayLayer();
    const host = hostElement();
    act(() => mountIsland(host));
    expect(layer.querySelector("[data-multica-popup-seat]")).not.toBeNull();

    act(() => unmountIsland(host));
    expect(layer.querySelector("[data-multica-popup-seat]")).toBeNull();
    expect(host.shadowRoot?.childNodes.length).toBe(0);
  });

  it("keeps its own seat on the document when the shell has no overlay layer", async () => {
    stubBackend();
    const host = hostElement();
    act(() => mountIsland(host));

    // No layer to join: the seat covers the viewport itself, so popups land
    // above the panel instead of inside its stacking context. What it must not
    // do is move back into the panel's shadow root — a press inside the island
    // would then read as an outside press Base UI drops (M-148).
    const seat = document.querySelector<HTMLElement>("[data-multica-popup-seat]");
    expect(seat).not.toBeNull();
    expect(seat?.parentElement).toBe(document.body);
    expect(seat?.style.position).toBe("fixed");
    expect(seat?.style.pointerEvents).toBe("none");
    expect(seat?.shadowRoot?.querySelector("[data-multica-portals]")).not.toBeNull();
    expect(host.shadowRoot?.querySelector("[data-multica-portals]")).toBeNull();

    await settle(() => {
      expect(host.shadowRoot?.textContent ?? "").toContain("Issues");
    });
  });

  it("moves into the shell's overlay layer when it is mounted after warm-up", async () => {
    stubBackend();
    const host = hostElement();
    // Lane z: the plugin warms the island up from a hook and the shell paints
    // its chrome — overlay layer included — a moment later.
    act(() => mountIsland(host));
    const portalHost = portalHostElement();
    expect(portalHost?.getRootNode()).toBe(
      document.querySelector("[data-multica-popup-seat]")?.shadowRoot,
    );
    expect(document.querySelector("[data-multica-popup-seat]")?.parentElement).toBe(document.body);

    const layer = overlayLayer();
    const { promise, resolve } = Promise.withResolvers<void>();
    setTimeout(resolve, 20);
    await act(async () => {
      await promise;
    });

    // Same portal container, new home: React's portals follow it, so an open
    // popup is not rebuilt — and the seat now stacks with the shell's overlays.
    const seat = layer.querySelector<HTMLElement>("[data-multica-popup-seat]");
    expect(seat).not.toBeNull();
    expect(seat?.shadowRoot?.querySelector("[data-multica-portals]")).toBe(portalHost);
    // One seat, not two: the document-level one is dropped as the layer takes
    // the container over.
    expect(document.querySelectorAll("[data-multica-popup-seat]")).toHaveLength(1);
  });
});

describe("property registration (M-148)", () => {
  it("registers Tailwind's @property rules on the document, once, outside the shadow root", async () => {
    stubBackend();
    let host!: HTMLElement;
    act(() => {
      host = startIsland(document);
    });

    // Chromium ignores `@property` inside a shadow tree, so the rules the
    // island's border/shadow/ring utilities read are registered on the shell's
    // document instead — from the stylesheet the build compiled, not a copy.
    const style = document.head.querySelector("style[data-multica-properties]");
    expect(style?.textContent ?? "").toMatch(/@property\s+--tw-border-style/);

    // The warm-up and the first rail click both start the island; the document
    // is served once, so nothing stacks.
    act(() => {
      startIsland(document);
    });
    expect(document.querySelectorAll("style[data-multica-properties]")).toHaveLength(1);

    // Still shadow-local where it belongs: the island's own sheet is unchanged.
    expect(host.shadowRoot?.querySelector("style[data-multica-properties]")).toBeNull();
    expect(document.querySelector("style[data-multica-styles]")).toBeNull();
  });
});

describe("modal store", () => {
  /**
   * The fork's pages do not own their dialogs: they call
   * `useModalStore.open(...)` and one component renders whatever it names. The
   * island mounted no such component, so on lane z every dialog — create
   * issue, delete confirm, set parent — was a click that did nothing (M-146).
   */
  it("renders the dialog a page opens, inside the island's shadow root", async () => {
    stubBackend();
    let host!: HTMLElement;
    act(() => {
      host = startIsland(document);
    });
    const seat = seatElement();
    act(() => attachIsland(seat, BOARD_ROUTE));

    await settle(() => {
      expect(host.shadowRoot?.textContent ?? "").toContain("Issues");
    });

    act(() => useModalStore.getState().open("create-issue"));

    await settle(() => {
      expect(dialogElement()).not.toBeNull();
    });

    // Portalled into the island's own container: the dialog has to be styled by
    // the island's sheet, which the seat's shadow root carries.
    expect(dialogElement()).not.toBeNull();
    expect(document.querySelector("[role='dialog']")).toBeNull();
    expect(host.shadowRoot?.querySelector("[role='dialog']")).toBeNull();

    act(() => useModalStore.getState().close());
    await settle(() => {
      expect(dialogElement()).toBeNull();
    });
  });

  /**
   * A dialog is a child of the portal container, not of the panel, and Base
   * UI's outside press does not dismiss a modal. Detaching the panel therefore
   * has to close it through the store, or a rail click leaves it open for the
   * next attach.
   */
  it("closes an open dialog when the island is detached", async () => {
    stubBackend();
    let host!: HTMLElement;
    act(() => {
      host = startIsland(document);
    });
    const seat = seatElement();
    act(() => attachIsland(seat, BOARD_ROUTE));

    await settle(() => {
      expect(host.shadowRoot?.textContent ?? "").toContain("Issues");
    });

    act(() => useModalStore.getState().open("create-issue"));
    await settle(() => {
      expect(dialogElement()).not.toBeNull();
    });

    act(() => detachIsland());
    expect(isIslandAttached()).toBe(false);
    expect(useModalStore.getState().modal).toBeNull();

    act(() => attachIsland(seat, BOARD_ROUTE));
    await settle(() => {
      expect(dialogElement()).toBeNull();
    });
  });
});


describe("shadowAppearanceCss", () => {
  it("scopes selector forms to the host, keeping their specificity", () => {
    const css = ":root { --x: 1; }\n:root.theme-light { --y: 2; }\n:root[data-theme] { --z: 3; }\nhtml.foo { --w: 4; }\n.theme-dark { --v: 5; }";
    const out = shadowAppearanceCss(css);
    expect(out).toContain(":host { --x: 1; }");
    expect(out).toContain(":host(.theme-light) { --y: 2; }");
    expect(out).toContain(":host([data-theme]) { --z: 3; }");
    expect(out).toContain(":host(.foo) { --w: 4; }");
    expect(out).toContain(":host(:where(.theme-dark)) { --v: 5; }");
  });

  it("keeps the whole compound inside :host() for theme options", () => {
    expect(shadowAppearanceCss('.theme-dark[data-theme-option-appearance="graphite"] { a: b }')).toBe(
      ':host(:where(.theme-dark)[data-theme-option-appearance="graphite"]) { a: b }',
    );
    expect(shadowAppearanceCss(".theme-light[data-x]:not(.is-focused) .y, :root:not(.dark) { a: b }")).toBe(
      ":host(:where(.theme-light)[data-x]:not(.is-focused)) .y, :host(:not(.dark)) { a: b }",
    );
  });

  it("generates both host and original selectors for .dark to support inner elements", () => {
    const result = shadowAppearanceCss(".dark { --bg: black; }\n.dark .shiki::before { a: b }");
    // Should have host version for the non-descendant .dark declaration
    expect(result).toContain(":host(:where(.dark))");
    // Should have the excluded version for non-descendant .dark (excludes island wrappers)
    expect(result).toContain(".dark:where(:not(.multica-island-surface, .multica-island-portals))");
    // Should leave descendant .dark selectors unchanged (covers both wrapper and inner nodes)
    expect(result).toContain(".dark .shiki::before { a: b }");
    // Should NOT have host version for the descendant selector
    expect(result).not.toContain(":host(:where(.dark)) .shiki::before");
  });

  it("is not confused by commas and quotes in comments", () => {
    expect(shadowAppearanceCss("/* Shape, shared: it's both. */\n.theme-light,\n.theme-dark { a: b }")).toBe(
      " \n:host(:where(.theme-light)),\n:host(:where(.theme-dark)) { a: b }",
    );
  });

  it("leaves class names, declarations, strings and at-rules alone", () => {
    const css = '@media (min-width: 1px) { .dark\\:x:is(.dark *) { content: ".dark {"; } }\n.theme-darker { a: b }';
    expect(shadowAppearanceCss(css)).toBe(css);
  });
});

describe("island theming", () => {
  it("applies the Mode setting to the island only", () => {
    stubBackend();
    const host = hostElement();
    act(() => mountIsland(host));
    act(() => setThemeMode("dark"));
    expect(host.classList.contains("dark")).toBe(true);
    expect(portalHostElement()!.classList.contains("dark")).toBe(true);
    expect(document.documentElement.classList.contains("dark")).toBe(false);
    act(() => setThemeMode("system"));
    expect(host.classList.contains("dark")).toBe(false);
  });
});
