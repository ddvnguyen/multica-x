import type * as vscode from "vscode";
import WebSocket from "ws";
import { readToken, serverUrl, workspaceSlug } from "./config";
import { listWorkspaces } from "./api";

/**
 * The host's shared realtime socket.
 *
 * One upstream connection for the whole host: it carries the workspace id or
 * slug the server requires (else the upgrade answers 400), authenticates with
 * the same cookie/token the relay uses, fans every incoming frame out to host
 * listeners (side bar, badges, status bar), and reconnects with backoff.
 *
 * Signed-out (or unconfigured) means disconnected: listeners see "offline"
 * rather than a failed socket. Cookie auth has no `auth_ack` frame — the
 * open event means connected and resets backoff.
 */

export type SharedSocketStatus = "offline" | "connecting" | "connected" | "reconnecting";

export interface IncomingFrame {
  type: string;
  payload?: unknown;
  actor_id?: string;
  actor_type?: string;
}

type Listener = (frame: IncomingFrame) => void;
type StatusListener = (status: SharedSocketStatus) => void;

const RECONNECT_BASE_MS = 1000;
const RECONNECT_MAX_MS = 30_000;

function authFrame(token: string): string {
  return JSON.stringify({ type: "auth", payload: { token } });
}

function isFrame(value: unknown): value is IncomingFrame {
  if (typeof value !== "object" || value === null) return false;
  if (!("type" in value)) return false;
  return typeof value.type === "string";
}

export class SharedSocket {
  private socket: WebSocket | null = null;
  private readonly listeners = new Set<Listener>();
  private readonly statusListeners = new Set<StatusListener>();
  private status: SharedSocketStatus = "offline";
  private reconnectTimer: ReturnType<typeof setTimeout> | null = null;
  private reconnectAttempt = 0;
  private connectGeneration = 0;
  private readonly getContext: () => Promise<vscode.ExtensionContext>;
  private readonly log: (message: string) => void;

  constructor(options: {
    getContext: () => Promise<vscode.ExtensionContext> | vscode.ExtensionContext;
    log: (message: string) => void;
  }) {
    this.getContext = async () => options.getContext();
    this.log = options.log;
  }

  onFrame(listener: Listener): vscode.Disposable {
    this.listeners.add(listener);
    return { dispose: () => void this.listeners.delete(listener) };
  }

  onStatus(listener: StatusListener): vscode.Disposable {
    this.statusListeners.add(listener);
    listener(this.status);
    return { dispose: () => void this.statusListeners.delete(listener) };
  }

  getStatus(): SharedSocketStatus {
    return this.status;
  }

  /** (Re)connect with the current settings; drops the old socket first. */
  async refresh(): Promise<void> {
    this.cancelReconnect();
    this.close(1000, "refresh");
    let context: vscode.ExtensionContext;
    try {
      context = await this.getContext();
    } catch {
      this.setStatus("offline");
      return;
    }
    const base = serverUrl().replace(/\/+$/, "");
    const token = await readToken(context);
    if (base === "" || token === null) {
      this.setStatus("offline");
      return;
    }
    // The server requires workspace_id or workspace_slug on the upgrade
    // (hub.go: 400 otherwise). The cookie alone is not enough.
    const workspace = await this.workspaceQuery(context);
    if (workspace === null) {
      this.setStatus("offline");
      return;
    }
    const target = base.startsWith("https:") ? `wss:${base.slice(6)}` : `ws:${base.slice(5)}`;
    const url = new URL(`${target}/ws`);
    for (const [name, value] of workspace) url.searchParams.set(name, value);
    url.searchParams.set("client_platform", "vscode");
    this.connect(url.toString(), token);
  }

  dispose(): void {
    this.cancelReconnect();
    this.close(1000, "dispose");
  }

  private async workspaceQuery(
    context: vscode.ExtensionContext,
  ): Promise<Array<[string, string]> | null> {
    const slug = workspaceSlug().trim();
    if (slug !== "") return [["workspace_slug", slug]];
    try {
      const workspaces = await listWorkspaces(context);
      const first = workspaces[0];
      if (first === undefined) return null;
      return [["workspace_id", first.id]];
    } catch {
      return null;
    }
  }

  private connect(url: string, token: string): void {
    const generation = ++this.connectGeneration;
    this.setStatus(this.reconnectAttempt > 0 ? "reconnecting" : "connecting");
    const socket = new WebSocket(url, {
      headers: {
        authorization: `Bearer ${token}`,
        cookie: `multica_auth=${token}`,
      },
    });
    this.socket = socket;
    socket.on("open", () => {
      if (generation !== this.connectGeneration) {
        socket.close();
        return;
      }
      // Cookie auth completes at upgrade: connected now, no auth_ack follows.
      // Token auth completes on the first frame below; the send starts it.
      socket.send(authFrame(token));
      this.reconnectAttempt = 0;
      this.setStatus("connected");
    });
    socket.on("message", (data) => {
      if (generation !== this.connectGeneration) return;
      let parsed: unknown;
      try {
        parsed = JSON.parse(data.toString());
      } catch {
        return;
      }
      if (!isFrame(parsed)) return;
      // The auth handshake ack is not a domain event.
      if (parsed.type === "auth_ack") {
        this.reconnectAttempt = 0;
        this.setStatus("connected");
        return;
      }
      // Token mode authenticates on the first frame; either way the first
      // authenticated frame means the socket is live.
      if (this.status !== "connected") this.setStatus("connected");
      for (const listener of this.listeners) {
        try {
          listener(parsed);
        } catch (error) {
          this.log(`shared socket listener failed: ${String(error)}`);
        }
      }
    });
    socket.on("close", (code, reason) => {
      if (generation !== this.connectGeneration) return;
      this.socket = null;
      this.log(`shared socket closed ${code} ${reason.toString()}`);
      this.scheduleReconnect();
    });
    socket.on("error", (error) => {
      if (generation !== this.connectGeneration) return;
      this.log(`shared socket error: ${error.message}`);
    });
  }

  private scheduleReconnect(): void {
    this.cancelReconnect();
    const delay = Math.min(
      RECONNECT_BASE_MS * 2 ** this.reconnectAttempt,
      RECONNECT_MAX_MS,
    );
    this.reconnectAttempt += 1;
    this.setStatus("reconnecting");
    this.reconnectTimer = setTimeout(() => {
      void this.refresh();
    }, delay);
  }

  private cancelReconnect(): void {
    if (this.reconnectTimer !== null) {
      clearTimeout(this.reconnectTimer);
      this.reconnectTimer = null;
    }
  }

  private close(code: number, reason: string): void {
    this.connectGeneration += 1;
    const socket = this.socket;
    this.socket = null;
    if (socket !== null) {
      socket.removeAllListeners();
      // ws emits an async 'error' when close() races CONNECTING; with every
      // listener removed that surfaces as an unhandled error. Swallow it.
      socket.on("error", () => {});
      if (
        socket.readyState === WebSocket.OPEN ||
        socket.readyState === WebSocket.CONNECTING
      ) {
        try {
          socket.close(code, reason);
        } catch {
          // Closing a half-open socket is best-effort.
        }
      }
    }
  }

  private setStatus(next: SharedSocketStatus): void {
    if (this.status === next) return;
    this.status = next;
    for (const listener of this.statusListeners) listener(next);
  }
}
