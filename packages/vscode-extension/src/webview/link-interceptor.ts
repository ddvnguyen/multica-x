import type { NavigationAdapter } from "../fork";
import { parseRoute } from "../shared/routes";

/**
 * Keep Multica links inside VS Code (M-741 slice 2 review).
 *
 * VS Code's webview preload posts `did-click-link` for every `<a href>`
 * click — even when the app already handled and prevented it. That leaked
 * internal navigation out of the editor two ways: Settings menu clicks
 * (absolute server-origin hrefs) raised code-server's "open the external
 * website?" dialog, and row or in-content links (route-relative hrefs)
 * opened a stray browser tab at `/moct/...`. Headless-browser tests cannot
 * see this; only the real workbench does.
 *
 * The host listener lives on `window`, which comes after `document`, while
 * React's handlers run at the root container — before `document`. So a
 * `document`-level bubble listener runs after every React handler and before
 * the host: it `stopPropagation()`s internal links so the host never sees
 * them, and navigates through the adapter when React did not already.
 */

export type LinkNavigate = Pick<NavigationAdapter, "push" | "openInNewTab">;

export type LinkIntent = "push" | "background-tab" | "foreground-tab";

interface ClickState {
  button: number;
  metaKey: boolean;
  ctrlKey: boolean;
  shiftKey: boolean;
  defaultPrevented: boolean;
  target: unknown;
}

interface AnchorLike {
  getAttribute(name: string): string | null;
}

/** The minimal document surface the installer touches (real or stubbed). */
export interface LinkDocument {
  addEventListener(
    type: string,
    listener: (event: MouseEvent) => void,
  ): void;
  removeEventListener(
    type: string,
    listener: (event: MouseEvent) => void,
  ): void;
}

/**
 * The workspace path an href addresses, or `null` when it is not an internal
 * Multica route. Route-relative hrefs (`/moct/issues`) are read directly;
 * absolute URLs must match the connected server's origin first, which is
 * what keeps `getShareableUrl` hrefs (absolute) and row hrefs (relative)
 * on the same path. Anything else — off-server URLs, `mailto:`, fragments,
 * non-route paths — is left for the host's existing `openExternal` path.
 */
export function internalPathForHref(
  href: string,
  serverUrl: string,
): string | null {
  const trimmed = href.trim();
  if (trimmed === "" || trimmed.startsWith("#")) return null;
  // A leading non-http(s) scheme (`mailto:`, `javascript:`, `vscode-…`) is
  // never internal. Absolute http(s) URLs fall through to the server-origin
  // check below; relative paths carry no scheme at all.
  const scheme = /^([a-zA-Z][a-zA-Z0-9+.-]*):/.exec(trimmed)?.[1]?.toLowerCase();
  if (scheme !== undefined && scheme !== "http" && scheme !== "https") return null;
  try {
    if (trimmed.startsWith("/")) {
      const url = new URL(trimmed, "http://multica.internal");
      const full = `${url.pathname}${url.search}${url.hash}`;
      return parseRoute(full) === null ? null : full;
    }
    const url = new URL(trimmed);
    if (url.protocol !== "http:" && url.protocol !== "https:") return null;
    if (serverUrl === "") return null;
    if (url.origin !== new URL(serverUrl).origin) return null;
    const full = `${url.pathname}${url.search}${url.hash}`;
    return parseRoute(full) === null ? null : full;
  } catch {
    return null;
  }
}

export function linkIntent(click: Pick<ClickState, "button" | "metaKey" | "ctrlKey" | "shiftKey">): LinkIntent {
  if (click.button === 1) return "background-tab";
  if (click.metaKey || click.ctrlKey) {
    return click.shiftKey ? "foreground-tab" : "background-tab";
  }
  return "push";
}

function isClosestable(target: unknown): target is { closest(selector: string): unknown } {
  if (target === null || typeof target !== "object") return false;
  if (!("closest" in target)) return false;
  return typeof target.closest === "function";
}

function isAnchorLike(value: unknown): value is AnchorLike {
  if (value === null || typeof value !== "object") return false;
  if (!("getAttribute" in value)) return false;
  return typeof value.getAttribute === "function";
}

function closestAnchor(target: unknown): AnchorLike | null {
  if (!isClosestable(target)) return null;
  const anchor = target.closest("a[href]");
  if (!isAnchorLike(anchor)) return null;
  return anchor;
}

/**
 * Route one click through the adapter. A click React already handled
 * (`defaultPrevented`) navigates nowhere here — the adapter call already
 * happened — but still stops propagation so the host does not open the
 * browser beside it.
 */
export function handleLinkEvent(
  click: ClickState & {
    preventDefault(): void;
    stopPropagation(): void;
  },
  navigate: LinkNavigate,
  serverUrl: string,
  middle: boolean,
): void {
  const anchor = closestAnchor(click.target);
  if (anchor === null) return;
  const raw = anchor.getAttribute("href");
  if (raw === null) return;
  const internal = internalPathForHref(raw, serverUrl);
  if (internal === null) {
    // External or unknown: only stop the leak when the app handled it
    // (an attachment modal, a gated action). Untouched links keep the
    // host's existing openExternal behavior, exactly once.
    if (click.defaultPrevented) click.stopPropagation();
    return;
  }
  click.stopPropagation();
  if (click.defaultPrevented) return;
  click.preventDefault();
  const intent = middle ? "background-tab" : linkIntent(click);
  if (intent !== "push" && navigate.openInNewTab !== undefined) {
    navigate.openInNewTab(
      internal,
      undefined,
      intent === "foreground-tab" ? { activate: true } : undefined,
    );
    return;
  }
  navigate.push(internal);
}

/**
 * Install the `document`-level bubble listeners. One call per surface (the
 * panel app and the side bar app each install their own); the returned
 * function removes both.
 */
export function installLinkInterceptor(
  navigate: LinkNavigate,
  serverUrl: string,
  doc: LinkDocument = globalThis.document as unknown as LinkDocument,
): () => void {
  const onClick = (event: MouseEvent): void => {
    handleLinkEvent(
      {
        button: event.button,
        metaKey: event.metaKey,
        ctrlKey: event.ctrlKey,
        shiftKey: event.shiftKey,
        defaultPrevented: event.defaultPrevented,
        target: event.target,
        preventDefault: () => event.preventDefault(),
        stopPropagation: () => event.stopPropagation(),
      },
      navigate,
      serverUrl,
      false,
    );
  };
  // A middle click never produces `click`, so it needs its own event.
  const onAuxClick = (event: MouseEvent): void => {
    if (event.button !== 1) return;
    handleLinkEvent(
      {
        button: event.button,
        metaKey: event.metaKey,
        ctrlKey: event.ctrlKey,
        shiftKey: event.shiftKey,
        defaultPrevented: event.defaultPrevented,
        target: event.target,
        preventDefault: () => event.preventDefault(),
        stopPropagation: () => event.stopPropagation(),
      },
      navigate,
      serverUrl,
      true,
    );
  };
  doc.addEventListener("click", onClick);
  doc.addEventListener("auxclick", onAuxClick);
  return () => {
    doc.removeEventListener("click", onClick);
    doc.removeEventListener("auxclick", onAuxClick);
  };
}
