/**
 * Which anchor clicks the document-level listener keeps inside the webview.
 *
 * VS Code's webview preload listens on `window` for every `<a href>` click and
 * posts `did-click-link`, even when the app already handled and prevented it.
 * React's handlers (AppLink, rich-content) run at the root container, before
 * `document` in the bubble phase; `window` comes after `document`. So this
 * module listens in the bubble phase on `document`: React has already run, and
 * an internal click only needs `stopPropagation()` to hide it from the host
 * preload — the app's own handler already navigated. A click React left alone
 * (a plain `<a>`, a markdown link) is prevented, stopped and routed here
 * through the caller-supplied `navigate`. External URLs keep flowing to the
 * host's `open-external` path exactly once.
 */

import { parseRoute } from "../shared/routes";

/** Path prefixes the backend serves, never a tab: downloads, uploads. */
const BACKEND_PREFIXES = ["/api/", "/uploads/"];

/**
 * The workspace path an href addresses on this deployment, or `null` when it
 * addresses anything else. A route-relative href is already one; an absolute
 * URL on the panel's own origin is one only past its origin prefix. Hash-only
 * (`#section`), other schemes (`mailto:`, `mention:`, `vscode:`) and foreign
 * origins are not.
 */
export function toWorkspacePath(
  href: string,
  serverUrl: string,
  slug: string,
): string | null {
  const raw = href.trim();
  if (raw === "" || raw.startsWith("#")) return null;
  if (raw.startsWith("/")) return resolvePath(raw, slug);
  const origin = normalizeOrigin(serverUrl);
  if (origin === null) return null;
  let url: URL;
  try {
    url = new URL(raw);
  } catch {
    return null;
  }
  if (url.origin.toLowerCase() !== origin) return null;
  const path = `${url.pathname}${url.search}${url.hash}`;
  if (path === "" || isBackendPath(path)) return null;
  return resolvePath(path, slug);
}

/** The hrefs this listener treats as Multica routes of one deployment. */
export function isInternalWebviewHref(href: string, serverUrl: string, slug: string): boolean {
  return toWorkspacePath(href, serverUrl, slug) !== null;
}

/**
 * Resolve a deployment-local path to the workspace path the navigation
 * adapter routes, or `null`. Backend paths are excluded first: `parseRoute`
 * reads the segment after the first as a page root, so `/api/attachments/…`
 * would otherwise parse as an attachment page and a download would open a
 * tab instead of the viewer. A slug-less legacy path (`/issues/M-1`) is
 * scoped under the workspace, mirroring `openLink`.
 */
function resolvePath(path: string, slug: string): string | null {
  if (isBackendPath(path)) return null;
  if (parseRoute(path) !== null) return path;
  if (slug !== "") {
    const scoped = `/${slug}${path.startsWith("/") ? path : `/${path}`}`;
    if (parseRoute(scoped) !== null) return scoped;
  }
  return null;
}

function isBackendPath(path: string): boolean {
  const lower = path.toLowerCase();
  return BACKEND_PREFIXES.some((prefix) => lower.startsWith(prefix));
}

function normalizeOrigin(serverUrl: string): string | null {
  const trimmed = serverUrl.trim().replace(/\/+$/, "");
  if (trimmed === "") return null;
  try {
    return new URL(trimmed).origin.toLowerCase();
  } catch {
    return null;
  }
}

/** A click the listener reroutes through the app instead of the host. */
export function isReroutableClick(event: Pick<MouseEvent, "button" | "metaKey" | "ctrlKey" | "shiftKey" | "altKey">): boolean {
  // Left click (plain or modified) and middle click. Shift-only stays native
  // on web (new window), but a webview has no window to open: the app opens a
  // tab through the same adapter the Settings search select already uses.
  if (event.button === 1) return true;
  if (event.button !== 0) return false;
  if (event.altKey) return false;
  return true;
}

/**
 * Install the bubble-phase document listener. Returns the uninstaller.
 * `navigate` receives the resolved workspace path and whether the click
 * asked for a tab (middle or modified): the caller passes the adapter call
 * the equivalent AppLink click would have run (push for a plain click,
 * `openInNewTab` for the rest), so every surface — AppLink rows, settings
 * entries, in-content links — behaves as one.
 */
export function installLinkInterceptor(options: {
  serverUrl: () => string;
  slug: () => string;
  navigate: (path: string, openInNewTab: boolean) => void;
}): () => void {
  const onClick = (event: MouseEvent): void => {
    if (!(event.target instanceof Element)) return;
    const anchor = event.target.closest("a[href]");
    if (anchor === null) return;
    if (!isReroutableClick(event)) return;
    const href = anchor.getAttribute("href") ?? "";
    const path = toWorkspacePath(href, options.serverUrl(), options.slug());
    // Not ours: external URL, backend file, unknown page — the host preload
    // owns whatever happens next.
    if (path === null) return;
    // Bubble phase, after React's root handler ran: hide the click from the
    // host preload on `window` (`preventDefault` alone does not stop it).
    // A click React already routed (`defaultPrevented`) navigates no second
    // time — that would open a duplicate tab. A click React left alone (a
    // plain `<a>`, a markdown link) is routed here.
    event.preventDefault();
    event.stopPropagation();
    if (event.defaultPrevented) return;
    options.navigate(path, event.button === 1 || event.metaKey || event.ctrlKey);
  };
  document.addEventListener("click", onClick);
  const onAuxClick = (event: MouseEvent): void => {
    if (event.button !== 1) return;
    if (!(event.target instanceof Element)) return;
    const anchor = event.target.closest("a[href]");
    if (anchor === null) return;
    const href = anchor.getAttribute("href") ?? "";
    const path = toWorkspacePath(href, options.serverUrl(), options.slug());
    if (path === null) return;
    // React's AppLink routes middle-click on `auxclick`; the bubble stop
    // above covers `click` only. Claim `auxclick` here as well so the
    // middle click navigates exactly once, as a background tab.
    event.preventDefault();
    event.stopPropagation();
    if (event.defaultPrevented) return;
    options.navigate(path, true);
  };
  document.addEventListener("auxclick", onAuxClick);
  return () => {
    document.removeEventListener("click", onClick);
    document.removeEventListener("auxclick", onAuxClick);
  };
}
