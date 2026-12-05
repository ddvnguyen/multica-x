import type { StorageAdapter } from "../fork";
import type {
  BootPayload,
  HostMessage,
  RequestBody,
  SidebarMessage,
  WebviewMessage,
} from "../shared/protocol";

/**
 * The webview half of the bridge.
 *
 * A VS Code webview has no network surface of its own — the panel's CSP blocks
 * `connect-src` and its origin cannot read a Multica cookie. So the two globals
 * the app already uses, `fetch` and `WebSocket`, are re-pointed at the extension
 * host: the same code paths in `@multica/core` that talk to the server on web
 * and desktop now talk through `postMessage`, and the token stays on the host.
 *
 * `apiBaseUrl` is a fixed, unroutable origin. It is non-empty on purpose: the
 * fork's inline-media hook fetches auth-gated images as blobs whenever the base
 * URL is not empty, which is exactly what a cookie-less document needs.
 */

export const BRIDGE_ORIGIN = "https://multica.vscode-bridge";
export const BRIDGE_WS = "wss://multica.vscode-bridge/ws";

interface VsCodeApi {
  postMessage(message: unknown): void;
  getState(): unknown;
  setState(state: unknown): void;
}

declare const acquireVsCodeApi: () => VsCodeApi;

declare global {
  interface Window {
    __MULTICA_BOOT__?: BootPayload;
  }
}

interface HttpResponse {
  status: number;
  statusText: string;
  headers: [string, string][];
  body: ArrayBuffer | null;
}

const api = acquireVsCodeApi();
let sequence = 0;
const nextId = (prefix: string): string => `${prefix}-${++sequence}`;

const pending = new Map<
  string,
  { resolve: (value: HttpResponse) => void; reject: (error: Error) => void }
>();
const sockets = new Map<string, BridgeWebSocket>();
const bootListeners = new Set<(payload: BootPayload) => void>();
let bootPromise: Promise<BootPayload> | null = null;
let resolveBoot: ((payload: BootPayload) => void) | null = null;

export function post(message: HostMessage | SidebarMessage): void {
  api.postMessage(message);
}

window.addEventListener("message", (event: MessageEvent) => {
  const message = event.data as WebviewMessage | undefined;
  if (message === undefined || message === null) return;
  switch (message.kind) {
    case "http-result": {
      const entry = pending.get(message.id);
      if (entry === undefined) return;
      pending.delete(message.id);
      entry.resolve(message);
      return;
    }
    case "http-error": {
      const entry = pending.get(message.id);
      if (entry === undefined) return;
      pending.delete(message.id);
      entry.reject(new Error(message.message));
      return;
    }
    case "ws-open":
      sockets.get(message.id)?._open();
      return;
    case "ws-message":
      sockets.get(message.id)?._message(message.data);
      return;
    case "ws-error":
      sockets.get(message.id)?._error();
      return;
    case "ws-closed":
      sockets.get(message.id)?._closed(message.code, message.reason);
      return;
    case "boot":
      window.__MULTICA_BOOT__ = message.payload;
      rememberRoute(message.payload.route);
      if (resolveBoot !== null) {
        const resolve = resolveBoot;
        resolveBoot = null;
        resolve(message.payload);
      }
      for (const listener of bootListeners) listener(message.payload);
      return;
  }
});

/** A fresh boot payload: the host sends one after sign-in or a config change. */
export function onBoot(
  listener: (payload: BootPayload) => void,
): () => void {
  bootListeners.add(listener);
  return () => bootListeners.delete(listener);
}

/** The host's boot payload, injected into the document or sent on `ready`. */
export function loadBoot(): Promise<BootPayload> {
  if (bootPromise !== null) return bootPromise;
  const injected = window.__MULTICA_BOOT__;
  if (injected !== undefined) {
    rememberRoute(injected.route);
    bootPromise = Promise.resolve(injected);
    return bootPromise;
  }
  bootPromise = new Promise<BootPayload>((resolve) => {
    resolveBoot = resolve;
    post({ kind: "ready" });
  });
  return bootPromise;
}

/** Persist the route so the serializer revives this tab, not the board. */
function rememberRoute(route: BootPayload["route"]): void {
  try {
    api.setState({ route });
  } catch {
    // State is a revive hint; a failure keeps the board fallback.
  }
}

/** Re-point the app's two network globals and its external-link opener. */
export function installNetwork(): void {
  window.fetch = bridgeFetch as typeof window.fetch;
  window.WebSocket = BridgeWebSocket as unknown as typeof WebSocket;
  window.open = ((url?: string | URL) => {
    if (url !== undefined) post({ kind: "open-external", url: String(url) });
    return null;
  }) as typeof window.open;
}

async function bridgeFetch(
  input: RequestInfo | URL,
  init?: RequestInit,
): Promise<Response> {
  const request = input instanceof Request ? input : null;
  const url = request !== null ? request.url : String(input);
  const method = (init?.method ?? request?.method ?? "GET").toUpperCase();
  const headers = mergeHeaders(request?.headers, init?.headers);
  const body = await encodeBody(request ?? undefined, init?.body);
  const id = nextId("http");

  const result = await new Promise<HttpResponse>((resolve, reject) => {
    pending.set(id, { resolve, reject });
    post({
      kind: "http",
      id,
      url,
      method,
      headers,
      ...(body === undefined ? {} : { body }),
    });
  });

  const responseHeaders = new Headers();
  for (const [name, value] of result.headers) responseHeaders.append(name, value);

  const empty =
    result.status === 204 || result.status === 205 || result.status === 304;
  return new Response(empty ? null : result.body, {
    status: result.status,
    statusText: result.statusText,
    headers: responseHeaders,
  });
}

function mergeHeaders(
  base?: HeadersInit,
  extra?: HeadersInit,
): Record<string, string> {
  const out: Record<string, string> = {};
  for (const source of [base, extra]) {
    if (source === undefined) continue;
    new Headers(source).forEach((value, name) => {
      out[name] = value;
    });
  }
  return out;
}

async function encodeBody(
  request: Request | undefined,
  body: BodyInit | null | undefined,
): Promise<RequestBody | undefined> {
  if (body === undefined || body === null) {
    if (request?.body !== null && request?.body !== undefined) {
      return {
        kind: "bytes",
        bytes: await request.clone().arrayBuffer(),
        contentType:
          request.headers.get("content-type") ?? "application/octet-stream",
      };
    }
    return undefined;
  }
  if (typeof body === "string") return { kind: "text", text: body };
  if (body instanceof URLSearchParams) {
    return { kind: "text", text: body.toString() };
  }
  if (body instanceof FormData) return encodeForm(body);
  if (body instanceof Blob) {
    return {
      kind: "bytes",
      bytes: await body.arrayBuffer(),
      contentType: body.type === "" ? "application/octet-stream" : body.type,
    };
  }
  if (body instanceof ArrayBuffer) {
    return { kind: "bytes", bytes: body, contentType: "application/octet-stream" };
  }
  if (ArrayBuffer.isView(body)) {
    return {
      kind: "bytes",
      bytes: body.buffer.slice(
        body.byteOffset,
        body.byteOffset + body.byteLength,
      ) as ArrayBuffer,
      contentType: "application/octet-stream",
    };
  }
  return undefined;
}

async function encodeForm(form: FormData): Promise<RequestBody> {
  const fields: { name: string; value: string }[] = [];
  const files: {
    name: string;
    filename: string;
    contentType: string;
    bytes: ArrayBuffer;
  }[] = [];
  for (const [name, value] of form.entries()) {
    if (typeof value === "string") {
      fields.push({ name, value });
      continue;
    }
    files.push({
      name,
      filename: value.name,
      contentType: value.type === "" ? "application/octet-stream" : value.type,
      bytes: await value.arrayBuffer(),
    });
  }
  return { kind: "form", fields, files };
}

/**
 * The subset of `WebSocket` the fork's client uses: constructor, the four
 * handlers, `send`, `close`, and the `readyState` constants.
 */
class BridgeWebSocket {
  static readonly CONNECTING = 0;
  static readonly OPEN = 1;
  static readonly CLOSING = 2;
  static readonly CLOSED = 3;

  readyState = BridgeWebSocket.CONNECTING;
  binaryType = "blob";
  onopen: ((event: Event) => void) | null = null;
  onmessage: ((event: MessageEvent) => void) | null = null;
  onclose: ((event: CloseEvent) => void) | null = null;
  onerror: ((event: Event) => void) | null = null;

  private readonly id: string;

  constructor(url: string | URL) {
    this.id = nextId("ws");
    sockets.set(this.id, this);
    post({ kind: "ws-connect", id: this.id, url: String(url) });
  }

  send(data: string | ArrayBufferLike | ArrayBufferView | Blob): void {
    post({
      kind: "ws-send",
      id: this.id,
      data: typeof data === "string" ? data : String(data),
    });
  }

  close(): void {
    if (this.readyState >= BridgeWebSocket.CLOSING) return;
    this.readyState = BridgeWebSocket.CLOSING;
    post({ kind: "ws-close", id: this.id });
    this._closed(1000, "closed by the panel");
  }

  addEventListener(): void {
    /* The fork assigns the on* handlers; nothing subscribes here. */
  }

  removeEventListener(): void {
    /* See addEventListener. */
  }

  _open(): void {
    this.readyState = BridgeWebSocket.OPEN;
    this.onopen?.(new Event("open"));
  }

  _message(data: string): void {
    this.onmessage?.({ data } as MessageEvent);
  }

  _error(): void {
    this.onerror?.(new Event("error"));
  }

  _closed(code: number, reason: string): void {
    this.readyState = BridgeWebSocket.CLOSED;
    sockets.delete(this.id);
    this.onclose?.({ code, reason } as CloseEvent);
  }
}

/** The panel's storage: synchronous reads over a map the host persists. */
export function createPanelStorage(
  initial: Record<string, string>,
): StorageAdapter {
  const map = new Map(Object.entries(initial));
  return {
    getItem(key) {
      return map.get(key) ?? null;
    },
    setItem(key, value) {
      map.set(key, value);
      post({ kind: "storage-set", key, value });
    },
    removeItem(key) {
      if (!map.delete(key)) return;
      post({ kind: "storage-delete", key });
    },
    keys() {
      return [...map.keys()];
    },
  };
}
