/**
 * Capture clicks on internal links before VS Code's webview preload sees them.
 *
 * VS Code's webview preload listens on `window` and posts `did-click-link`
 * for every `<a href>` click — even when the app already handled it and
 * called `preventDefault()`. The leak sent every internal click out to the
 * browser: Settings menus raised the "open the external website?" dialog and
 * rows opened a stray 404 tab (M-741 slice 2 review).
 *
 * The capture runs on `document` in the bubble phase. React's root handler
 * sits at the root container, which precedes `document` on the bubble path,
 * so the app's own handler (navigation, permission gate, drag guard) has
 * already run. This listener only makes the click invisible to the preload:
 * `preventDefault()` plus `stopPropagation()`, the latter keeping `window`
 * listeners from running at all. Genuinely external links are left alone —
 * the fork's own handlers `window.open` them and the bridge turns that into
 * the host's single `openExternal` path.
 *
 * The classification is `parseRoute`'s: a relative or server-origin href
 * that names a route the tabs can show is internal. Anything else (external
 * URLs, unparseable paths, right-button clicks, `download` anchors,
 * `target="_blank"` handoffs the app owns) passes through untouched.
 */

import type { LinkClickIntent } from "../fork";
import { resolveClickIntent } from "../fork";
import { parseRoute } from "../shared/routes";

/** What the document listener needs from an `<a href>` it walked up to. */
export interface ClickedAnchor {
  /** Raw `href` attribute value. */
  href: string;
  /** Lowercased `target` attribute value, or "" when absent. */
  target: string;
  /** Whether the anchor carries a `download` attribute. */
  download: boolean;
}

export interface ClickModifiers {
  button: number;
  metaKey: boolean;
  ctrlKey: boolean;
  shiftKey: boolean;
  defaultPrevented: boolean;
}

export interface CapturedLink {
  /** In-app path the anchor names (relative form, query kept). */
  href: string;
  intent: LinkClickIntent;
  /**
   * True when the app's own handler already ran and cancelled the event
   * (permission gate, drag guard, attachment modal). The listener must still
   * hide the click from the preload but must not navigate twice.
   */
  handled: boolean;
}

/**
 * Whether a raw anchor href could name an in-app route. A site-relative href
 * always can; an absolute one must sit on the server's own origin. Anything
 * else is external (or unparseable) and is never captured.
 */
export function isCapturableHref(href: string, serverUrl: string): boolean {
  return resolvePath(href, serverUrl) !== null;
}

/** Resolve an anchor href to the in-app path it names; `null` when external. */
export function resolvePath(href: string, serverUrl: string): string | null {
  const trimmed = href.trim();
  if (trimmed === "" || trimmed.startsWith("#")) return null;
  const lower = trimmed.toLowerCase();
  if (
    lower.startsWith("javascript:") ||
    lower.startsWith("data:") ||
    lower.startsWith("blob:") ||
    lower.startsWith("mention:") ||
    lower.startsWith("vscode:") ||
    lower.startsWith("command:") ||
    lower.startsWith("mailto:") ||
    lower.startsWith("tel:")
  ) {
    return null;
  }
  if (trimmed.startsWith("/")) {
    // `//other.example/x` names another host, not this site.
    if (trimmed.startsWith("//")) return null;
    return checkRoute(trimmed);
  }
  let target: URL;
  let expected: URL;
  try {
    const base = serverUrl === "" ? "https://link.invalid" : serverUrl;
    target = new URL(trimmed, base);
    expected = new URL(base);
  } catch {
    return null;
  }
  if (target.origin !== expected.origin) return null;
  return checkRoute(`${target.pathname}${target.search}${target.hash}`);
}

/** Keep the href only when it names a route the tabs can show. */
function checkRoute(path: string): string | null {
  return parseRoute(path) === null ? null : path;
}

/** Read the capture-relevant attributes off a real anchor element. */
export function readAnchor(element: HTMLAnchorElement): ClickedAnchor {
  return {
    href: element.getAttribute("href") ?? "",
    target: (element.getAttribute("target") ?? "").toLowerCase(),
    download: element.hasAttribute("download"),
  };
}

/**
 * Stop an anchor click from reaching VS Code's webview preload and report
 * the navigation the adapter should still perform. Returns `null` when the
 * click is not a capture target: non-anchor clicks, right-button clicks,
 * `download` anchors, `target="_blank"` handoffs, external hrefs, and
 * shift-clicks (the browser owns those where they matter; the fork maps
 * shift-alone to a plain push only where it owns the surface too).
 */
export function captureLinkClick(
  anchor: ClickedAnchor | null,
  click: ClickModifiers,
  serverUrl: string,
): CapturedLink | null {
  if (anchor === null) return null;
  if (click.button !== 0 && click.button !== 1) return null;
  if (anchor.download) return null;
  if (anchor.target === "_blank") return null;
  const resolved = resolvePath(anchor.href, serverUrl);
  if (resolved === null) return null;
  if (click.defaultPrevented) return { href: resolved, intent: "push", handled: true };
  if (click.shiftKey && !click.metaKey && !click.ctrlKey) return null;
  const intent = resolveClickIntent(click);
  return { href: resolved, intent, handled: false };
}

/**
 * Install the capture on a panel or side-bar document.
 *
 * `navigate` is the adapter call the click would have made: `push` for a
 * plain click, a tab open for a modified or middle click. React's handlers
 * run first; a click they cancelled (`handled`) is hidden from the preload
 * without navigating twice.
 */
export function installLinkCapture(
  serverUrl: string,
  navigate: (href: string, intent: LinkClickIntent) => void,
): () => void {
  const onClick = (event: MouseEvent): void => {
    const anchor = event.target instanceof Element ? event.target.closest("a[href]") : null;
    const captured =
      anchor instanceof HTMLAnchorElement
        ? captureLinkClick(readAnchor(anchor), event, serverUrl)
        : null;
    if (captured === null) return;
    event.preventDefault();
    event.stopPropagation();
    if (!captured.handled) navigate(captured.href, captured.intent);
  };
  const onAuxClick = (event: MouseEvent): void => {
    if (event.button !== 1) return;
    onClick(event);
  };
  document.addEventListener("click", onClick);
  document.addEventListener("auxclick", onAuxClick);
  return () => {
    document.removeEventListener("click", onClick);
    document.removeEventListener("auxclick", onAuxClick);
  };
}
