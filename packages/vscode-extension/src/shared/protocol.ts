/**
 * Wire protocol between a webview panel and the extension host.
 *
 * Every byte the panels exchange with Multica crosses this boundary: the
 * webview has no network surface of its own (`connect-src 'none'`), and the
 * extension host is the only half that holds the token. Requests, WebSocket
 * frames and file transfers are therefore plain messages, never a local port.
 */

/**
 * A place a panel can show: one board, one issue, one singleton list, or any
 * other workspace page by its workspace-relative path (M-741 slice 2).
 *
 * `page.path` is what follows the workspace slug — `projects`,
 * `projects/<id>`, `skills/<id>` — so the route table in `routes.ts` decides
 * which paths are pages and the panel mounts the page that path names.
 */
export type RouteDescriptor =
  | { view: "board"; query?: string }
  | { view: "inbox"; query?: string }
  | { view: "decisions"; query?: string }
  | { view: "my-issues"; query?: string }
  | { view: "issue"; issueId: string; deliverable?: string; query?: string }
  | { view: "page"; path: string; query?: string };

export interface FormField {
  name: string;
  value: string;
}

export interface FormFile {
  name: string;
  filename: string;
  contentType: string;
  bytes: ArrayBuffer;
}

/** A request body after the webview has serialized it for postMessage. */
export type RequestBody =
  | { kind: "text"; text: string }
  | { kind: "bytes"; bytes: ArrayBuffer; contentType: string }
  | { kind: "form"; fields: FormField[]; files: FormFile[] };

/** What a side bar asks the host to do. A side bar never navigates itself. */
export type SidebarMessage =
  | { kind: "sidebar-open-route"; route: RouteDescriptor }
  | { kind: "sidebar-reload" };

/** A side bar's fixed area: one Activity Bar icon and side bar per area. */
export type SidebarFixedArea = "work" | "docs" | "team";

/** What the panel asks the host to do. */
export type HostMessage =
  | { kind: "ready" }
  | {
      kind: "http";
      id: string;
      url: string;
      method: string;
      headers: Record<string, string>;
      body?: RequestBody;
    }
  | { kind: "ws-connect"; id: string; url: string }
  | { kind: "ws-send"; id: string; data: string }
  | { kind: "ws-close"; id: string }
  | {
      kind: "open-panel";
      route: RouteDescriptor;
      activate?: boolean;
      /** The sender's own tab is replaced, not left behind beside the new one. */
      replace?: boolean;
      /** Open beside the sender instead of in the active column. */
      beside?: boolean;
    }
  | { kind: "open-file"; path: string; line?: number }
  | { kind: "route-change"; route: RouteDescriptor }
  | { kind: "open-external"; url: string }
  | { kind: "download"; url: string; filename: string }
  | { kind: "storage-set"; key: string; value: string }
  | { kind: "storage-delete"; key: string }
  | { kind: "sign-in" }
  | { kind: "reload" }
  | { kind: "notify"; level: "info" | "warning" | "error"; message: string };
/** What the host sends back. */
export type WebviewMessage =
  | {
      kind: "http-result";
      id: string;
      status: number;
      statusText: string;
      headers: [string, string][];
      body: ArrayBuffer | null;
    }
  | { kind: "http-error"; id: string; message: string }
  | { kind: "ws-open"; id: string }
  | { kind: "ws-message"; id: string; data: string }
  | { kind: "ws-error"; id: string; message: string }
  | { kind: "ws-closed"; id: string; code: number; reason: string }
  | { kind: "boot"; payload: BootPayload }

/**
 * What a panel needs before its first render.
 *
 * The token is deliberately absent: it lives in the host only, and the panels
 * learn whether one exists, never what it is.
 */
export interface BootPayload {
  route: RouteDescriptor;
  serverUrl: string;
  workspaceSlug: string;
  storage: Record<string, string>;
  signedIn: boolean;
  version: string;
  /** Present only in a side bar: its fixed area and the active tab. */
  sidebar?: {
    area: SidebarFixedArea;
    activeRoute: RouteDescriptor | null;
    activeSlug: string;
  };
}
