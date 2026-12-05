import type { RouteDescriptor } from "./protocol";

/**
 * Paths a panel can show, shared by both halves.
 *
 * The paths are the web app's own (`/<slug>/issues`, `/<slug>/issues/<key>`), so
 * a link copied out of Multica opens the same resource here and a view that
 * builds a path for the web needs no second dialect.
 */
export const BOARD_ROUTE: RouteDescriptor = { view: "board" };

/** A singleton view with no depth: one tab per view. */
export type SingletonView = "board" | "inbox" | "decisions" | "my-issues";
/** The workspace path a singleton view renders as. */
export function singletonPath(view: SingletonView): string {
  return view === "board" ? "issues" : view;
}

 /** One panel per resource: the board, or one issue. */
 export function panelKey(route: RouteDescriptor): string {
  switch (route.view) {
    case "board":
    case "inbox":
    case "decisions":
    case "my-issues":
      return route.view;
    case "issue":
      return `issue:${route.issueId}`;
  }
 }
 
 export function panelTitle(route: RouteDescriptor): string {
  switch (route.view) {
    case "board":
      return "Multica Board";
    case "inbox":
      return "Multica Inbox";
    case "decisions":
      return "Multica Decisions";
    case "my-issues":
      return "Multica My issues";
    case "issue":
      return `Multica ${route.issueId}`;
  }
}

/**
 * An issue tab reads `M-123 · title` once the host knows the title; before
 * that it reads the raw id. One function so panels, side bar and quick picks
 * spell it the same way.
 */
export function issueTabTitle(identifier: string, title?: string): string {
  const clean = title?.trim();
  return clean === undefined || clean === "" ? `Multica ${identifier}` : `${identifier} · ${clean}`;
 }

function queryOf(raw: string): string | undefined {
  const query = raw.startsWith("?") ? raw.slice(1) : raw;
  return query === "" ? undefined : query;
}

/**
 * Read a route out of a workspace path.
 *
 * `/<slug>/issues` is the board and `/<slug>/issues/<key>` its one depth;
 * `/<slug>/inbox`, `/<slug>/decisions` and `/<slug>/my-issues` are singleton
 * views with no depth. An optional query carries through because each page's
 * own filters live there. `null` is any path this host cannot show; callers
 * refuse it rather than open a blank panel.
 */
export function parseRoute(path: string): RouteDescriptor | null {
  const hash = path.indexOf("#");
  const withoutHash = hash === -1 ? path : path.slice(0, hash);
  const mark = withoutHash.indexOf("?");
  const pathname = mark === -1 ? withoutHash : withoutHash.slice(0, mark);
  const query = queryOf(mark === -1 ? "" : withoutHash.slice(mark + 1));

  const parts = pathname.split("/").filter((part) => part !== "");
  const at = parts.indexOf("issues");
  if (at !== -1) {
    const id = parts[at + 1];
    if (id === undefined) {
      return query === undefined ? { view: "board" } : { view: "board", query };
    }
    if (parts.length > at + 2) return null;
    const issueId = decodeURIComponent(id);
    return query === undefined
      ? { view: "issue", issueId }
      : { view: "issue", issueId, query };
  }

  const tail = parts[parts.length - 1];
  if (tail === "inbox" || tail === "decisions" || tail === "my-issues") {
    if (parts.length < 2) return null;
    return query === undefined ? { view: tail } : { view: tail, query };
  }
  return null;
}

/** The workspace path a route renders as, query included. */
export function routePath(slug: string, route: RouteDescriptor): string {
  const base = `/${slug}`;
  const pathname =
    route.view === "board"
      ? `${base}/issues`
      : route.view === "issue"
        ? `${base}/issues/${encodeURIComponent(route.issueId)}`
        : `${base}/${route.view}`;
  return route.query === undefined || route.query === ""
    ? pathname
    : `${pathname}?${route.query}`;
}

/** The path a route shows before its workspace is known. */
export function routeTail(route: RouteDescriptor): string {
  return routePath("w", route);
}

/**
 * The side bar's tab-follow decision: follow the tab only when the reported
 * tab changes (keyed by route+slug), so a second tab in the same area still
 * pulls the panel back, while a press wins over every re-report of the same
 * tab. Pure so the webview and its tests share it.
 */
export function followArea<Area extends string>(
  current: Area,
  followed: Area | null,
  tabKey: string,
  lastTabKey: string | null,
): { area: Area; lastTabKey: string | null } {
  if (followed === null || tabKey === lastTabKey) return { area: current, lastTabKey };
  return { area: followed, lastTabKey: tabKey };
}
