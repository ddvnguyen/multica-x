import type { NavigationAdapter } from "../fork";
import type { StoreApi } from "zustand/vanilla";
import type { TabsState } from "./tabs";
import { resourceKeyForUrl } from "./tabs";

/**
 * The island's own navigation, across the five places the sidebar menu opens.
 *
 * dsh gives a plugin one `main` cell per rail row and no router of its own, so
 * the island keeps a path-shaped adapter rather than teaching the views about a
 * second router: `push` parses the path the same way the web app's routes would
 * and swaps which page is mounted.
 *
 * Q8 — hide, do not delete. The fork still ships GitHub and Slack integrations,
 * billing, autopilots and squads; this panel simply never exposes them. There
 * is no dashboard chrome here (no sidebar, no command palette), and a
 * navigation to anything outside the seven families below is refused rather than
 * mounted, so a stray link in a shared component cannot open a surface the epic
 * asked to keep out of dsh. The code stays in the fork.
 */
export const HIDDEN_AREAS = [
  "integrations/github",
  "integrations/slack",
  "billing",
  "squads",
] as const;

/**
 * The families of page, each named after its path segment.
 *
 * Five are the rail's and sub-nav's; Docs and Autopilots (M-846 B2) have no
 * rail row and open from the header, so they are families for routing only.
 */
export const ISLAND_FAMILIES = [
  "issues",
  "agents",
  "skills",
  "inbox",
  "threads",
  "decisions",
  "chat",
  "settings",
  "docs",
  "autopilots",
] as const;

export type IslandFamily = (typeof ISLAND_FAMILIES)[number];

/** A route plus the query/fragment it was addressed with, when it had one. */
type WithQuery<Route> = Route & { query?: string; hash?: string };

/**
 * One place the island renders.
 *
 * Detail views are their family's single-segment depth (`agents/<id>`); a
 * family without one (`inbox`, `chat`) addresses its state through the query,
 * which is why every member may carry one. The tier-config page
 * (`agents/tiers`, M-661) is an agents-family sibling of the agent detail:
 * the web app serves TierConfigPage at that path and the panel must render it
 * instead of an agent with id "tiers".
 */
export type IslandRoute =
  | WithQuery<{ view: "board" }>
  | WithQuery<{ view: "issue"; issueId: string }>
  | WithQuery<{ view: "project"; projectId: string }>
  | WithQuery<{ view: "agents" }>
  | WithQuery<{ view: "agent"; agentId: string }>
  | WithQuery<{ view: "tier-config" }>
  | WithQuery<{ view: "skills" }>
  | WithQuery<{ view: "skill"; skillId: string }>
  | WithQuery<{ view: "inbox" }>
  | WithQuery<{ view: "threads" }>
  | WithQuery<{ view: "decisions" }>
  | WithQuery<{ view: "chat" }>
  | WithQuery<{ view: "settings" }>
  | WithQuery<{ view: "docs" }>
  | WithQuery<{ view: "doc"; docId: string }>
  | WithQuery<{ view: "doc-folder"; folderId: string }>
  | WithQuery<{ view: "doc-history"; docId: string }>
  | WithQuery<{ view: "autopilots" }>
  | WithQuery<{ view: "autopilot"; autopilotId: string }>
  | WithQuery<{ view: "runtime"; machineId: string }>
  | WithQuery<{
    view: "runtime-settings";
    machineId: string;
    runtimeId: string;
  }>;

export const BOARD_ROUTE: IslandRoute = { view: "board" };

/** The route that opens each family: one per rail entry. */
export const FAMILY_ROOTS: Record<IslandFamily, IslandRoute> = {
  issues: BOARD_ROUTE,
  agents: { view: "agents" },
  skills: { view: "skills" },
  inbox: { view: "inbox" },
  threads: { view: "threads" },
  decisions: { view: "decisions" },
  chat: { view: "chat" },
  settings: { view: "settings" },
  docs: { view: "docs" },
  autopilots: { view: "autopilots" },
};

function isFamily(segment: string): segment is IslandFamily {
  return (ISLAND_FAMILIES as readonly string[]).includes(segment);
}

/** Query text without the leading `?` or a trailing fragment; `""` is none. */
function normalizeQuery(raw: string): string {
  const hash = raw.indexOf("#");
  const query = hash === -1 ? raw : raw.slice(0, hash);
  return query.startsWith("?") ? query.slice(1) : query;
}

/**
 * Read an island route out of a workspace path.
 *
 * `/w/issues` and `/w/issues/MUL-12` are the board and one issue; `/w/agents`,
 * `/w/skills`, `/w/inbox`, `/w/decisions`, `/w/chat` and `/w/settings` are the other six
 * entries, with `/w/agents/<id>` and `/w/skills/<id>` as their detail depth.
 * `/w/runtimes/<machine>` and `/w/runtimes/<machine>/runtime/<id>` are the
 * runtime detail depth (M-349): the rows of the Runtimes settings tab push
 * these workspace paths, and the island keeps the Settings family selected.
 * `null` means the path is not one of the places this panel owns.
 */
export function parseIslandRoute(path: string): IslandRoute | null {
  const hashMark = path.indexOf("#");
  const withoutHash = hashMark === -1 ? path : path.slice(0, hashMark);
  const hash = hashMark === -1 ? "" : path.slice(hashMark + 1);
  const mark = withoutHash.indexOf("?");
  const pathname = mark === -1 ? withoutHash : withoutHash.slice(0, mark);
  const query = normalizeQuery(mark === -1 ? "" : withoutHash.slice(mark + 1));

  /** Attach the query and fragment the path was addressed with. */
  const withExtras = <Route extends IslandRoute>(route: Route): IslandRoute => {
    const next: IslandRoute = { ...route };
    if (query !== "") next.query = query;
    if (hash !== "") next.hash = hash;
    return next;
  };

  const parts = pathname.split("/").filter((part) => part !== "");
  // Runtimes live under Settings (`extraDeviceTabs`), but the shared page
  // pushes workspace paths (`/<slug>/runtimes/...`). Read those here: the
  // `settings` family below only sees `/settings`, so without this every row
  // click is refused and the detail never opens (M-349).
  const runtimeRoute = parseRuntimesPath(parts);
  if (runtimeRoute !== null) {
    return withExtras(runtimeRoute);
  }
  // A project row in the Work panel links to `/<slug>/projects/<id>`. It is
  // the project's issues view, not a family root, so it is handled like the
  // Runtimes detail paths instead of joining ISLAND_FAMILIES.
  const projectRoute = parseProjectPath(parts);
  if (projectRoute !== null) {
    return withExtras(projectRoute);
  }
  const at = parts.findIndex(isFamily);
  if (at === -1) return null;
  const route = parseFamilyPath(parts[at] as IslandFamily, parts.slice(at + 1));
  if (route === null) return null;
  return withExtras(route);
}

/**
 * Read the runtimes paths the shared page pushes: `/<slug>/runtimes`,
 * `/<slug>/runtimes/<machine>` and `/<slug>/runtimes/<machine>/runtime/<id>`
 * (see `packages/core/paths/paths.ts`). The list row returns to the Settings
 * tab that owns the Runtimes device page; the two detail shapes render the
 * fork's own detail pages. `null` is anything else.
 */
function parseRuntimesPath(parts: string[]): IslandRoute | null {
  if (parts.length < 2 || parts[1] !== "runtimes") return null;
  const [machineId, second, runtimeId, ...extra] = parts.slice(2);
  if (machineId === undefined) return { view: "settings", query: "tab=runtimes" };
  if (machineId === "" || extra.length > 0) return null;
  if (second === undefined) {
    return { view: "runtime", machineId: decodeURIComponent(machineId) };
  }
  if (second === "runtime" && runtimeId !== undefined && runtimeId !== "") {
    return {
      view: "runtime-settings",
      machineId: decodeURIComponent(machineId),
      runtimeId: decodeURIComponent(runtimeId),
    };
  }
  return null;
}

/**
 * Read the Work panel's project link: `/<slug>/projects/<id>`. The id is the
 * only segment; `/projects` itself and deeper paths are refused.
 */
function parseProjectPath(parts: string[]): IslandRoute | null {
  if (parts.length < 2 || parts[1] !== "projects") return null;
  const [projectId, ...extra] = parts.slice(2);
  if (projectId === undefined || projectId === "" || extra.length > 0) return null;
  return { view: "project", projectId: decodeURIComponent(projectId) };
}

function parseFamilyPath(
  family: IslandFamily,
  rest: string[],
): IslandRoute | null {
  // `docs/folders/<id>` is the one two-segment shape (the web app's doc
  // folder page); every other family is at most one segment deep.
  if (family === "docs" && rest[0] === "folders") {
    const folderId = rest[1];
    if (rest.length !== 2 || folderId === undefined || folderId === "") {
      return null;
    }
    return { view: "doc-folder", folderId: decodeURIComponent(folderId) };
  }
  if (family === "docs" && rest[1] === "history" && rest.length === 2) {
    const docId = rest[0];
    return docId === undefined || docId === ""
      ? null
      : { view: "doc-history", docId: decodeURIComponent(docId) };
  }
  if (rest.length > 1) return null;
  const id = rest[0];
  switch (family) {
    case "issues":
      if (id === undefined) return BOARD_ROUTE;
      return { view: "issue", issueId: decodeURIComponent(id) };
    case "agents":
      if (id === undefined) return { view: "agents" };
      // `agents/new` is the creation flow, which this panel does not render;
      // refusing it is the same scoping decision as the hidden areas above.
      if (id === "new") return null;
      // Tier config (M-661): the web app serves TierConfigPage at
      // `agents/tiers`; parse it as the panel route instead of an agent
      // detail with id "tiers".
      if (id === "tiers") return { view: "tier-config" };
      return { view: "agent", agentId: decodeURIComponent(id) };
    case "skills":
      if (id === undefined) return { view: "skills" };
      return { view: "skill", skillId: decodeURIComponent(id) };
    case "inbox":
      return id === undefined ? { view: "inbox" } : null;
    case "threads":
      return id === undefined ? { view: "threads" } : null;
    case "decisions":
      return id === undefined ? { view: "decisions" } : null;
    case "chat":
      return id === undefined ? { view: "chat" } : null;
    case "settings":
      // The settings page addresses its tab through the query, not a segment.
      return id === undefined ? { view: "settings" } : null;
    case "docs":
      if (id === undefined) return { view: "docs" };
      if (id === "" ) return null;
      return { view: "doc", docId: decodeURIComponent(id) };
    case "autopilots":
      if (id === undefined) return { view: "autopilots" };
      if (id === "" ) return null;
      return { view: "autopilot", autopilotId: decodeURIComponent(id) };
  }
}

/** The path an island route renders as, without its query. */
export function islandPathname(slug: string, route: IslandRoute): string {
  const base = `/${slug}`;
  switch (route.view) {
    case "board":
      return `${base}/issues`;
    case "issue":
      return `${base}/issues/${encodeURIComponent(route.issueId)}`;
    case "project":
      return `${base}/projects/${encodeURIComponent(route.projectId)}`;
    case "agents":
      return `${base}/agents`;
    case "agent":
      return `${base}/agents/${encodeURIComponent(route.agentId)}`;
    case "tier-config":
      return `${base}/agents/tiers`;
    case "skills":
      return `${base}/skills`;
    case "skill":
      return `${base}/skills/${encodeURIComponent(route.skillId)}`;
    case "inbox":
      return `${base}/inbox`;
    case "threads":
      return `${base}/threads`;
    case "decisions":
      return `${base}/decisions`;
    case "chat":
      return `${base}/chat`;
    case "settings":
      return `${base}/settings`;
    case "docs":
      return `${base}/docs`;
    case "doc":
      return `${base}/docs/${encodeURIComponent(route.docId)}`;
    case "doc-folder":
      return `${base}/docs/folders/${encodeURIComponent(route.folderId)}`;
    case "doc-history":
      return `${base}/docs/${encodeURIComponent(route.docId)}/history`;
    case "autopilots":
      return `${base}/autopilots`;
    case "autopilot":
      return `${base}/autopilots/${encodeURIComponent(route.autopilotId)}`;
    case "runtime":
      return `${base}/runtimes/${encodeURIComponent(route.machineId)}`;
    case "runtime-settings":
      return `${base}/runtimes/${encodeURIComponent(route.machineId)}/runtime/${encodeURIComponent(route.runtimeId)}`;
  }
}

/** The path an island route renders as, query and fragment included. */
export function islandPath(slug: string, route: IslandRoute): string {
  const pathname = islandPathname(slug, route);
  const query =
    route.query === undefined || route.query === "" ? "" : `?${route.query}`;
  const hash = route.hash === undefined || route.hash === "" ? "" : `#${route.hash}`;
  return `${pathname}${query}${hash}`;
}

/**
 * Where a detail view returns to, or `null` for a family root.
 *
 * The window's history is the island's history (M-197); this is only the
 * fallback behind a tab that has nowhere to go — a detail view restored from
 * storage, whose family root was never visited — and a family root reports
 * that there is nothing behind it.
 */
export function islandParent(route: IslandRoute): IslandRoute | null {
  switch (route.view) {
    case "issue":
    case "project":
      return BOARD_ROUTE;
    case "agent":
    case "tier-config":
      return FAMILY_ROOTS.agents;
    case "skill":
      return FAMILY_ROOTS.skills;
    case "runtime":
    case "runtime-settings":
      return { view: "settings", query: "tab=runtimes" };
    case "doc":
    case "doc-folder":
    case "doc-history":
      return FAMILY_ROOTS.docs;
    case "autopilot":
      return FAMILY_ROOTS.autopilots;
    default:
      return null;
  }
}

/** Stable identity of a route, for remount boundaries and test assertions. */
export function islandRouteKey(route: IslandRoute): string {
  switch (route.view) {
    case "issue":
      return `issue:${route.issueId}`;
    case "project":
      return `project:${route.projectId}`;
    case "agent":
      return `agent:${route.agentId}`;
    case "skill":
      return `skill:${route.skillId}`;
    case "runtime":
      return `runtime:${route.machineId}`;
    case "runtime-settings":
      return `runtime-settings:${route.machineId}:${route.runtimeId}`;
    case "doc":
      return `doc:${route.docId}`;
    case "doc-folder":
      return `doc-folder:${route.folderId}`;
    case "doc-history":
      return `doc-history:${route.docId}`;
    case "autopilot":
      return `autopilot:${route.autopilotId}`;
    default:
      return route.view;
  }
}

export interface IslandNavigationOptions {
  slug: string;
  route?: IslandRoute;
  tabs?: StoreApi<TabsState>;
  onChange?: (route: IslandRoute) => void;
  /** Reports a refused destination; used for one diagnostic, never for UI. */
  onRefused?: (path: string) => void;
}

function focusExistingResourceTab(
  tabs: StoreApi<TabsState>,
  path: string,
): void {
  const state = tabs.getState();
  const existing = state.tabs.find(
    (tab) => resourceKeyForUrl(tab.url) === resourceKeyForUrl(path),
  );
  if (existing !== undefined && existing.id !== state.activeId) {
    state.focusTab(existing.id);
  }
}

export function createIslandNavigation({
  slug,
  route: initialRoute = BOARD_ROUTE,
  tabs,
  onChange,
  onRefused,
}: IslandNavigationOptions): NavigationAdapter {
  const currentRoute = (): IslandRoute => {
    if (tabs) {
      const st = tabs.getState();
      const active = st.tabs.find((t) => t.id === st.activeId);
      if (active) {
        const r = parseIslandRoute(active.url);
        if (r !== null) return r;
      }
    }
    return initialRoute;
  };

  const go = (path: string): void => {
    const next = parseIslandRoute(path);
    if (next === null) {
      onRefused?.(path);
      return;
    }
    if (tabs) {
      focusExistingResourceTab(tabs, path);
      tabs.getState().push(path);
    }
    onChange?.(next);
  };

  const replaceGo = (path: string): void => {
    const next = parseIslandRoute(path);
    if (next === null) {
      onRefused?.(path);
      return;
    }
    if (tabs) {
      focusExistingResourceTab(tabs, path);
      tabs.getState().replace(path);
    } else {
      // fallback: no-op history
    }
    onChange?.(next);
  };

  const route = currentRoute();

  /**
   * Announce where the window landed after a history move.
   *
   * Back and Forward walk the window's one history (M-197), which may land in
   * another tab; the store has already pointed `activeId` at that tab and set
   * its URL, so the route to announce is read back from the store rather than
   * assumed to belong to the tab the move started in.
   */
  const announceActive = () => {
    const landed = currentRoute();
    onChange?.(landed);
  };

  const back = () => {
    if (tabs && tabs.getState().back()) {
      announceActive();
      return;
    }
    // Nothing behind it in the window's history: a detail view still returns
    // to its family root, which is the only Back a freshly restored tab has.
    const p = islandParent(currentRoute());
    if (p !== null) onChange?.(p);
  };

  const forward = () => {
    if (tabs && tabs.getState().forward()) announceActive();
  };

  const canGoBackFn = () => {
    if (tabs) {
      const r = currentRoute();
      return tabs.getState().canGoBack(r);
    }
    return islandParent(route) !== null;
  };

  const openInNewTab = (
    path: string,
    _title?: string,
    opts?: { activate?: boolean },
  ) => {
    const next = parseIslandRoute(path);
    if (next === null) {
      onRefused?.(path);
      return;
    }
    if (tabs) {
      tabs.getState().openTab(path, { activate: opts?.activate === true });
      if (opts?.activate === true) {
        onChange?.(next);
      }
    } else {
      onChange?.(next);
    }
  };

  return {
    push: go,
    replace: replaceGo,
    back,
    get pathname() {
      const activeUrl = tabs?.getState().activeTab()?.url;
      const path = activeUrl ?? islandPathname(slug, currentRoute());
      const queryOrHash = path.search(/[?#]/);
      return queryOrHash === -1 ? path : path.slice(0, queryOrHash);
    },
    get searchParams() {
      return new URLSearchParams(currentRoute().query ?? "");
    },
    get hash() {
      const fragment = currentRoute().hash ?? "";
      return fragment === "" ? "" : `#${fragment}`;
    },
    openInNewTab,
    getShareableUrl: () => "",
    canGoBack: canGoBackFn,
    forward,
  };
}
