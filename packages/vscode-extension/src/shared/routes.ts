import type { RouteDescriptor } from "./protocol";

/**
 * Paths a panel can show, shared by both halves.
 *
 * The paths are the web app's own (`/<slug>/issues`, `/<slug>/issues/<key>`), so
 * a link copied out of Multica opens the same resource here and a view that
 * builds a path for the web needs no second dialect.
 */

export const BOARD_ROUTE: RouteDescriptor = { view: "board" };

/** One panel per resource: the board, or one issue. */
export function panelKey(route: RouteDescriptor): string {
  return route.view === "board" ? "board" : `issue:${route.issueId}`;
}

export function panelTitle(route: RouteDescriptor): string {
  return route.view === "board" ? "Multica Board" : `Multica ${route.issueId}`;
}

function queryOf(raw: string): string | undefined {
  const query = raw.startsWith("?") ? raw.slice(1) : raw;
  return query === "" ? undefined : query;
}

/**
 * Read a route out of a workspace path.
 *
 * `/<slug>/issues` is the board and `/<slug>/issues/<key>` its one depth, with
 * an optional query carried through because the board's own filters live there.
 * `null` is any path this host cannot show; callers refuse it rather than open
 * a blank panel.
 */
export function parseRoute(path: string): RouteDescriptor | null {
  const hash = path.indexOf("#");
  const withoutHash = hash === -1 ? path : path.slice(0, hash);
  const mark = withoutHash.indexOf("?");
  const pathname = mark === -1 ? withoutHash : withoutHash.slice(0, mark);
  const query = queryOf(mark === -1 ? "" : withoutHash.slice(mark + 1));

  const parts = pathname.split("/").filter((part) => part !== "");
  const at = parts.indexOf("issues");
  if (at === -1) return null;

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

/** The workspace path a route renders as, query included. */
export function routePath(slug: string, route: RouteDescriptor): string {
  const base = `/${slug}`;
  const pathname =
    route.view === "board"
      ? `${base}/issues`
      : `${base}/issues/${encodeURIComponent(route.issueId)}`;
  return route.query === undefined || route.query === ""
    ? pathname
    : `${pathname}?${route.query}`;
}

/** The path a route shows before its workspace is known. */
export function routeTail(route: RouteDescriptor): string {
  return routePath("w", route);
}
