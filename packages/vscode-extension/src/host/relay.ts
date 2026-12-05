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
 * One relay serves one panel. Sockets therefore need no cross-panel id
 * namespacing, and a closed panel takes its upstream connections with it.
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

export class Relay {
  private readonly sockets = new Map<string, WebSocket>();
  private readonly options: RelayOptions;

  constructor(options: RelayOptions) {
    this.options = options;
  }

  dispose(): void {
    for (const socket of this.sockets.values()) socket.terminate();
    this.sockets.clear();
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

  async connect(message: ConnectMessage, post: Post): Promise<void> {
    try {
      const token = await this.credential();
      const target = this.resolve(message.url);
      const url = `${target.protocol === "https:" ? "wss:" : "ws:"}//${target.host}${target.pathname}${target.search}`;
      const socket = new WebSocket(url, {
        headers: {
          authorization: `Bearer ${token}`,
          cookie: `${AUTH_COOKIE}=${token}`,
          origin: target.origin,
        },
      });
      this.sockets.set(message.id, socket);
      socket.on("open", () => {
        this.options.log(`ws connected ${target.pathname}`);
        post({ kind: "ws-open", id: message.id });
      });
      socket.on("message", (data) =>
        post({ kind: "ws-message", id: message.id, data: data.toString() }),
      );
      socket.on("close", (code, reason) => {
        this.options.log(`ws closed ${code} ${reason.toString()}`);
        this.sockets.delete(message.id);
        post({
          kind: "ws-closed",
          id: message.id,
          code,
          reason: reason.toString(),
        });
      });
      socket.on("error", (error) => {
        this.options.log(`ws error: ${describe(error)}`);
        post({ kind: "ws-error", id: message.id, message: describe(error) });
      });
    } catch (error) {
      post({ kind: "ws-error", id: message.id, message: describe(error) });
    }
  }

  send(id: string, data: string): void {
    const socket = this.sockets.get(id);
    if (socket?.readyState === WebSocket.OPEN) socket.send(data);
  }

  close(id: string): void {
    const socket = this.sockets.get(id);
    if (socket === undefined) return;
    this.sockets.delete(id);
    socket.close();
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
