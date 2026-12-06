import type { NavigationAdapter } from "../fork";
import { post } from "./bridge";
import type { RouteDescriptor } from "../shared/protocol";
import { panelKey, parseRoute, routePath, splitRoutePath } from "../shared/routes";

/**
 * Navigation across VS Code panels.
 *
 * The fork's pages navigate the way they do on web: they push a workspace path.
 * Here a path means "somewhere" rather than "somewhere in this document" — a
 * path that names another tab's resource opens (or focuses) that tab, and a
 * path that stays inside this tab (a second Inbox row, a saved view, a Settings
 * section) is applied here so the host can forward the fresh query later.
 *
 * `pathname` is the query-free path: shared pages build `${pathname}?tab=…`, so
 * a pathname that already carried a query produced `tab=members?tab=tokens`
 * and only the first click worked (M-741 slice 2 review).
 */
export function createPanelNavigation(options: {
  slug: string;
  serverUrl: string;
  getRoute: () => RouteDescriptor;
  setRoute: (route: RouteDescriptor) => void;
}): NavigationAdapter {
  const history: RouteDescriptor[] = [];

  const go = (path: string, replace: boolean): void => {
    const next = parseRoute(path);
    if (next === null) return;
    const current = options.getRoute();
    if (panelKey(next) !== panelKey(current)) {
      // Another tab's resource: open or focus it, never mount it here, where
      // the panel key and the tab title would keep naming the old page. A
      // `replace` hands its own tab over instead of leaving it behind.
      post({ kind: "open-panel", route: next, activate: true, replace });
      return;
    }
    if (!replace) history.push(current);
    const changed = JSON.stringify(current) !== JSON.stringify(next);
    options.setRoute(next);
    // Same-tab query changes (second Inbox row, saved view) stay in this
    // document: tell the host the new route so a later reveal forwards the
    // fresh filters and the side bar highlight follows this tab.
    if (changed) post({ kind: "route-change", route: next });
  };

  return {
    push(path) {
      go(path, false);
    },
    replace(path) {
      go(path, true);
    },
    back() {
      const previous = history.pop();
      if (previous !== undefined) options.setRoute(previous);
    },
    get pathname() {
      // Query-free: pages append their own `?…` to this.
      return splitRoutePath(routePath(options.slug, options.getRoute())).pathname;
    },
    get searchParams() {
      return new URLSearchParams(options.getRoute().query ?? "");
    },
    hash: "",
    openInNewTab(path, _title, opts) {
      const next = parseRoute(path);
      if (next === null) return;
      post({
        kind: "open-panel",
        route: next,
        // A background tab keeps focus where the person was: beside the
        // sender without activating. Explicit "open in new tab" activates.
        // `open-panel` defaults `activate` to true, so spell false out.
        activate: opts?.activate === true,
        beside: true,
      });
    },
    getShareableUrl(path) {
      return options.serverUrl === "" ? path : `${options.serverUrl}${path}`;
    },
    canGoBack() {
      return history.length > 0;
    },
    forward() {
      /* Panels have no forward history of their own; VS Code owns that. */
    },
  };
}
