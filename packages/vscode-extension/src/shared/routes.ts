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

/**
 * Every other page the web app routes, by the first segment under the
 * workspace slug (M-741 slice 2). This is the route table: a path reaches a
 * tab only if its root is here, so the side bar can never open a tab that
 * mounts nothing. Issues, Inbox, Decisions and My issues keep their own views
 * above because they carry filter state of their own.
 *
 * `label` is the tab title's noun; `detail` says the page takes a resource id
 * (the second segment) so the title can name it.
 */
export interface PageRootSpec {
  label: string;
  detail?: string;
}

export const PAGE_ROOTS: Record<string, PageRootSpec> = {
  projects: { label: "Projects", detail: "Project" },
  autopilots: { label: "Autopilots", detail: "Autopilot" },
  runtimes: { label: "Runtimes", detail: "Runtime" },
  docs: { label: "Docs", detail: "Doc" },
  skills: { label: "Skills", detail: "Skill" },
  agents: { label: "Agents", detail: "Agent" },
  members: { label: "Members", detail: "Member" },
  squads: { label: "Squads", detail: "Squad" },
  views: { label: "Views" },
  apps: { label: "Apps", detail: "App" },
  chat: { label: "Chat" },
  attachments: { label: "Attachment" },
  usage: { label: "Usage" },
  settings: { label: "Settings" },
};

/**
 * One panel per resource: the board, one issue, or one page path. A page is
 * keyed by its whole path, so `squads/<id>` and `squads` are two tabs while a
 * query forwarded to either stays in the tab that owns it.
 */
export function panelKey(route: RouteDescriptor): string {
  switch (route.view) {
    case "board":
    case "inbox":
    case "decisions":
    case "my-issues":
      return route.view;
    case "issue":
      return `issue:${route.issueId}`;
    case "page":
      return `page:${route.path}`;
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
    case "page":
      return `Multica ${pageTitle(route.path)}`;
  }
}

/**
 * The tab title for a page path: `Projects`, `Project 01a2…`, `Doc history`.
 * A path outside the table (a deep link nothing mounts) names its own tail
 * rather than showing an empty title.
 */
export function pageTitle(path: string): string {
  const segments = path.split("/").filter((part) => part !== "");
  const root = segments[0] === undefined ? "" : segments[0];
  const spec = PAGE_ROOTS[root];
  if (spec === undefined) {
    const tail = segments[segments.length - 1];
    return tail === undefined ? "Multica" : tail;
  }
  if (root === "attachments") return spec.label;
  const id = segments[1];
  if (id === undefined) return spec.label;
  const last = segments[segments.length - 1] ?? id;
  // The creation flow's own pages are titled by what they do, not by a
  // resource id (M-741 slice 2 review).
  if (root === "agents" && id === "new") {
    if (segments[2] === "done") return "Agent created";
    return "New agent";
  }
  if (spec.detail === undefined) return spec.label;
  if (root === "docs" && last === "history") return `${spec.detail} history`;
  if (root === "docs" && id === "folders") return "Doc folder";
  return `${spec.detail} ${decodeURIComponent(last)}`;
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
 * views with no depth. Every other page is `page` with the path that follows
 * the slug when its root is in `PAGE_ROOTS`. An optional query carries through
 * because each page's own filters live there. `null` is any path this host
 * cannot show; callers refuse it rather than open a blank panel.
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
    // `issues/<id>/deliverables/<name>` is the issue opened on one version of
    // a deliverable (apps/desktop routes.tsx), not a separate page.
    const isDeliverable = parts[at + 2] === "deliverables" && parts[at + 4] === undefined;
    if (parts.length > at + 2 && !isDeliverable) return null;
    if (isDeliverable && parts[at + 3] === undefined) return null;
    const issueId = decodeURIComponent(id);
    const deliverable = isDeliverable
      ? decodeURIComponent(parts[at + 3] as string)
      : undefined;
    return {
      view: "issue",
      issueId,
      ...(deliverable === undefined ? {} : { deliverable }),
      ...(query === undefined ? {} : { query }),
    };
  }

  const tail = parts[parts.length - 1];
  if (tail === "inbox" || tail === "decisions" || tail === "my-issues") {
    if (parts.length < 2) return null;
    return query === undefined ? { view: tail } : { view: tail, query };
  }

  // The first segment is the workspace slug, so a page is read from the
  // second one onward; a bare `/<slug>` is not a page.
  const root = parts[1];
  if (root !== undefined && PAGE_ROOTS[root] !== undefined) {
    const page = parts.slice(1).join("/");
    return query === undefined ? { view: "page", path: page } : { view: "page", path: page, query };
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
        ? route.deliverable === undefined
          ? `${base}/issues/${encodeURIComponent(route.issueId)}`
          : `${base}/issues/${encodeURIComponent(route.issueId)}/deliverables/${encodeURIComponent(route.deliverable)}`
        : route.view === "page"
          ? `${base}/${route.path}`
          : `${base}/${route.view}`;
  return route.query === undefined || route.query === ""
    ? pathname
    : `${pathname}?${route.query}`;
}

/**
 * Split a full route path into the query-free pathname a panel matches rows
 * against and the raw query a page filters by. The adapters must keep the
 * two apart: a pathname carrying `?…` matches no row and an empty
 * `searchParams` hides the open filter.
 */
export function splitRoutePath(full: string): { pathname: string; search: string } {
  const mark = full.indexOf("?");
  if (mark === -1) return { pathname: full, search: "" };
  return { pathname: full.slice(0, mark), search: full.slice(mark + 1) };
}

/**
 * What the side bar reports for the active tab. A null route (no Multica tab
 * open) reports an empty pathname so no row lights — never the board
 * fallback, which would light "All issues" beside Welcome.
 */
export function sidebarActivePath(
  route: RouteDescriptor | null,
  slug: string,
  activeSlug: string,
): { pathname: string; search: string } {
  if (route === null) return { pathname: "", search: "" };
  return splitRoutePath(routePath(activeSlug === "" ? slug : activeSlug, route));
}

/** The path a route shows before its workspace is known. */
export function routeTail(route: RouteDescriptor): string {
  return routePath("w", route);
}
