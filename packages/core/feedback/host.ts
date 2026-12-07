"use client";

/**
 * Host detection for the report-issue tracer (M-788 S1).
 *
 * Sniffs which shell the app runs in: dsh island, portal iframe, VS Code
 * webview, code-server, desktop (Electron preload), or plain browser. Shells
 * may register explicitly via `setRegisteredHost` and sniffing is the
 * fallback (M-787 plan). SSR-safe: every check guards `window` and returns
 * "browser" without one.
 */

export type FeedbackHost =
  | "dsh"
  | "portal"
  | "vscode"
  | "code-server"
  | "desktop"
  | "browser";

let registeredHost: FeedbackHost | null = null;

/** A shell that knows itself registers here; detectHost prefers this. */
export function setRegisteredHost(host: FeedbackHost | null): void {
  registeredHost = host;
}

interface WindowProbes {
  acquireVsCodeApi?: unknown;
  desktopAPI?: unknown;
  electron?: unknown;
  __MMX_HOST__?: string;
}

function sniffHost(): FeedbackHost {
  if (typeof window === "undefined") return "browser";
  const w = window as unknown as WindowProbes & Window;
  // dsh island: same markers the island client already reads in
  // dsh-plugin/src/client/island.ts (ui-workspace mount namespace).
  const wRecord = w as unknown as Record<string, unknown>;
  if (
    typeof wRecord["__multicaDshIsland"] !== "undefined" ||
    w.__MMX_HOST__ === "dsh" ||
    (typeof document !== "undefined" &&
      document.documentElement?.hasAttribute("data-multica-island") === true)
  ) {
    return "dsh";
  }
  // VS Code webview injects acquireVsCodeApi before any script runs.
  if (typeof w.acquireVsCodeApi === "function") return "vscode";
  // code-server rewrites the origin path; the query param survives proxying.
  if (
    typeof window.location !== "undefined" &&
    /code-server|vscode/i.test(
      `${window.location.pathname}${window.location.search}`,
    )
  ) {
    return "code-server";
  }
  // Desktop: same signals as detectShortcutRuntime (core/shortcuts/platform).
  if (w.desktopAPI || w.electron) return "desktop";
  if (
    typeof navigator !== "undefined" &&
    /Electron/i.test(navigator.userAgent)
  ) {
    return "desktop";
  }
  // Portal: embedded in an iframe the app did not create itself.
  try {
    if (window.parent !== window) return "portal";
  } catch {
    // Cross-origin access to window.parent throws on read; if merely naming it
    // throws the page is embedded. Fall through to portal.
    return "portal";
  }
  return "browser";
}

export function detectHost(): FeedbackHost {
  return registeredHost ?? sniffHost();
}

export interface HostContextPayload {
  host: FeedbackHost;
  version?: string;
  workspace?: string;
  route?: string;
  viewport?: string;
  theme?: string;
}

/** Collects the report payload's host context (M-788 S1 scope). */
export function collectHostContext(opts?: {
  version?: string;
  workspace?: string;
}): HostContextPayload {
  const payload: HostContextPayload = { host: detectHost() };
  if (opts?.version) payload.version = opts.version;
  if (opts?.workspace) payload.workspace = opts.workspace;
  if (typeof window !== "undefined") {
    payload.route = `${window.location.pathname}${window.location.search}`;
    payload.viewport = `${window.innerWidth}x${window.innerHeight}`;
  }
  if (
    typeof document !== "undefined" &&
    document.documentElement?.dataset?.theme
  ) {
    payload.theme = document.documentElement.dataset.theme;
  }
  return payload;
}
