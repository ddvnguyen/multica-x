import WebSocket from "ws";
import type {
  HostMessage,
  RequestBody,
  WebviewMessage,
} from "../shared/protocol";

/**
 * The host half of the bridge: the only place a token exists.
 *
 * The webview asks for a URL and the relay resolves it against the configured
 * server, adds the credential, and returns bytes. The panel's own origin is
 * `vscode-webview://…`, so nothing it sends could carry a Multica cookie even if
 * it wanted to; the token never enters that document.
 *
 * One relay serves one PanelManager: HTTP requests stay per-panel, while
 * WebSocket connects to the same upstream URL share one socket and fan every
 * frame out to each bridge id, so 6 open tabs hold 1 realtime connection.
 * Closing a panel's bridge id unsubscribes that id only; closing the manager
 * takes the upstream sockets with it.
 */

type Post = (message: WebviewMessage) => void;
type HttpMessage = Extract<HostMessage, { kind: "http" }>;
type ConnectMessage = Extract<HostMessage, { kind: "ws-connect" }>;

const AUTH_COOKIE = "multica_auth";
/** Headers the host owns; a panel cannot override them. */
const HOST_HEADERS = new Set([
  "authorization",
  "cookie",
  "host",
  "origin",
  "referer",
  "content-length",
  "connection",
]);

export interface RelayOptions {
  serverUrl(): string;
  token(): Promise<string | null>;
  workspaceSlug(): string;
  log(message: string): void;
}

interface SharedUpstream {
  socket: WebSocket;
  members: Map<string, Post>;
}

export class Relay {
  /** Upstream URL → the one live socket plus the bridge ids fed from it. */
  private readonly shared = new Map<string, SharedUpstream>();
  private readonly options: RelayOptions;

  constructor(options: RelayOptions) {
    this.options = options;
  }

  dispose(): void {
    for (const upstream of this.shared.values()) upstream.socket.terminate();
    this.shared.clear();
  }

  /** The URL the panel addressed, resolved against the configured server. */
  private resolve(url: string): URL {
    const base = this.options.serverUrl();
    if (base === "") {
      throw new Error("Set multica.serverUrl to the Multica server address.");
    }
    const parsed = new URL(url);
    const root = base.replace(/\/+$/, "");
    return new URL(`${root}${parsed.pathname}${parsed.search}`);
  }

  private async credential(): Promise<string> {
    const token = await this.options.token();
    if (token === null) {
      throw new Error("Multica is not signed in. Run “Multica: Sign In”.");
    }
    return token;
  }

  async handleHttp(message: HttpMessage, post: Post): Promise<void> {
    const started = Date.now();
    try {
      const token = await this.credential();
      const target = this.resolve(message.url);
      const headers = new Headers();
      for (const [name, value] of Object.entries(message.headers)) {
        if (HOST_HEADERS.has(name.toLowerCase())) continue;
        headers.set(name, value);
      }
      headers.set("authorization", `Bearer ${token}`);
      headers.set("cookie", `${AUTH_COOKIE}=${token}`);

      const init: RequestInit = {
        method: message.method,
        headers,
        redirect: "manual",
      };
      if (message.body !== undefined) init.body = encodeBody(message.body);

      const response = await fetch(target, init);
      const body =
        response.status === 204 || response.status === 205 || response.status === 304
          ? null
          : await response.arrayBuffer();
      this.options.log(
        `${message.method} ${target.pathname} → ${response.status} (${Date.now() - started}ms)`,
      );
      post({
        kind: "http-result",
        id: message.id,
        status: response.status,
        statusText: response.statusText,
        headers: [...response.headers.entries()],
        body,
      });
    } catch (error) {
      this.options.log(`request failed: ${describe(error)}`);
      post({ kind: "http-error", id: message.id, message: describe(error) });
    }
  }

  async connect(
    message: ConnectMessage,
    post: Post,
    namespace = "",
  ): Promise<void> {
    const id = `${namespace}${message.id}`;
    const reply: Post = (outgoing) => {
      // Bridge ids are panel-local; re-address frames to this panel's id.
      if ("id" in outgoing) {
        const local = outgoing as { id: string };
        if (local.id.startsWith(namespace)) {
          local.id = local.id.slice(namespace.length);
        }
      }
      post(outgoing);
    };
    try {
      const token = await this.credential();
      const target = this.resolve(message.url);
      const url = `${target.protocol === "https:" ? "wss:" : "ws:"}//${target.host}${target.pathname}${target.search}`;
      this.attach(url, token, id, target, reply, namespace);
    } catch (error) {
      reply({ kind: "ws-error", id: message.id, message: describe(error) });
    }
  }

  private attach(
    url: string,
    token: string,
    id: string,
    target: URL,
    post: Post,
    namespace: string,
  ): void {
    const existing = this.shared.get(url);
    if (existing !== undefined) {
      existing.members.set(id, post);
      // A joiner on an open socket missed the handshake, so hand it over
      // now. A connecting socket has not fired `open` yet: its handler fans
      // out to every member, joiner included, so posting now would double it.
      if (existing.socket.readyState === WebSocket.OPEN) {
        const local = namespace === "" ? id : id.slice(namespace.length);
        post({ kind: "ws-open", id: local });
      }
      return;
    }
    const members = new Map<string, Post>([[id, post]]);
    const socket = new WebSocket(url, {
      headers: {
        authorization: `Bearer ${token}`,
        cookie: `${AUTH_COOKIE}=${token}`,
        origin: target.origin,
      },
    });
    this.shared.set(url, { socket, members });
    socket.on("open", () => {
      this.options.log(`ws connected ${target.pathname}`);
      for (const [memberId, send] of members) send({ kind: "ws-open", id: memberId });
    });
    socket.on("message", (data) => {
      const text = data.toString();
      for (const [memberId, send] of members) {
        send({ kind: "ws-message", id: memberId, data: text });
      }
    });
    socket.on("close", (code, reason) => {
      this.options.log(`ws closed ${code} ${reason.toString()}`);
      this.shared.delete(url);
      for (const [memberId, send] of members) {
        send({ kind: "ws-closed", id: memberId, code, reason: reason.toString() });
      }
    });
    socket.on("error", (error) => {
      this.options.log(`ws error: ${describe(error)}`);
      for (const [memberId, send] of members) {
        send({ kind: "ws-error", id: memberId, message: describe(error) });
      }
    });
  }

  send(id: string, data: string, namespace = ""): void {
    const key = `${namespace}${id}`;
    // A joiner's auth frame authenticates its bridge only; it is consumed
    // here and never forwarded upstream (the socket already authenticated).
    if (isAuthFrame(data)) return;
    for (const upstream of this.shared.values()) {
      if (!upstream.members.has(key)) continue;
      if (upstream.socket.readyState === WebSocket.OPEN) upstream.socket.send(data);
      return;
    }
  }

  /** Drop one panel's ids (on dispose) without touching other panels. */
  detach(namespace: string): void {
    if (namespace === "") return;
    for (const [url, upstream] of this.shared) {
      for (const key of [...upstream.members.keys()]) {
        if (key.startsWith(namespace)) upstream.members.delete(key);
      }
      if (upstream.members.size === 0) {
        upstream.socket.close();
        this.shared.delete(url);
      }
    }
  }

  close(id: string, namespace = ""): void {
    const key = `${namespace}${id}`;
    for (const [url, upstream] of this.shared) {
      if (!upstream.members.has(key)) continue;
      upstream.members.delete(key);
      if (upstream.members.size === 0) {
        upstream.socket.close();
        this.shared.delete(url);
      }
      return;
    }
  }

  /** Number of live upstream sockets; tests prove the sharing claim. */
  upstreamCount(): number {
    return this.shared.size;
  }

  /** Fetch one attachment for a save dialog; the panel never sees the bytes. */
  async fetchBytes(url: string): Promise<ArrayBuffer> {
    const token = await this.credential();
    const response = await fetch(this.resolve(url), {
      headers: {
        authorization: `Bearer ${token}`,
        cookie: `${AUTH_COOKIE}=${token}`,
      },
      redirect: "manual",
    });
    if (!response.ok) {
      throw new Error(`download responded ${response.status}`);
    }
    return response.arrayBuffer();
  }
}

function isAuthFrame(data: string): boolean {
  try {
    const parsed: unknown = JSON.parse(data);
    return (
      typeof parsed === "object" &&
      parsed !== null &&
      "type" in parsed &&
      parsed.type === "auth"
    );
  } catch {
    return false;
  }
}

function encodeBody(body: RequestBody): BodyInit {
  switch (body.kind) {
    case "text":
      return body.text;
    case "bytes":
      return new Blob([body.bytes], { type: body.contentType });
    case "form": {
      const form = new FormData();
      for (const field of body.fields) form.append(field.name, field.value);
      for (const file of body.files) {
        form.append(
          file.name,
          new Blob([file.bytes], { type: file.contentType || "application/octet-stream" }),
          file.filename,
        );
      }
      return form;
    }
  }
}

export function describe(error: unknown): string {
  if (error instanceof Error) return error.message;
  return String(error);
}
