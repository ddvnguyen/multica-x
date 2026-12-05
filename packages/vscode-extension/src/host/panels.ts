import * as fs from "node:fs/promises";
import * as os from "node:os";
import * as path from "node:path";
import * as vscode from "vscode";
import type { BootPayload, HostMessage, RouteDescriptor, WebviewMessage } from "../shared/protocol";
import { panelKey, panelTitle } from "../shared/routes";
import { readStorage, readToken, serverUrl, workspaceSlug, writeStorage } from "./config";
import { renderWebviewHtml } from "./html";
import { Relay, describe } from "./relay";

/**
 * The panels, one per resource.
 *
 * The Owner asked for VS Code's own tabs rather than one SPA: the board is a
 * panel, an issue is a panel, and clicking an issue from the board opens its
 * tab instead of replacing the board. Each panel gets its own relay and its own
 * React tree, so nothing is shared but the extension host.
 *
 * `retainContextWhenHidden` keeps a background tab's state and its queries
 * alive — that is what makes a tab click feel like a tab click rather than a
 * cold boot.
 */

export interface PanelOptions {
  activate?: boolean;
  beside?: boolean;
}

/** Only ordinary web and mail links may leave the editor. */
const EXTERNAL_SCHEMES = new Set(["http", "https", "mailto"]);

/** Global-state key for the open tab list; global so folder switches keep it. */
export const OPEN_TABS_KEY = "multica.openTabs";

export interface PanelManagerOptions {
  /** Resolve an issue title for `M-123 · title` tab names. */
  resolveTitle?: (issueId: string) => Promise<string | undefined>;
}
interface Entry {
  panel: vscode.WebviewPanel;
  route: RouteDescriptor;
  relay: Relay;
  disposables: vscode.Disposable[];
}

export class PanelManager implements vscode.Disposable {
  private readonly entries = new Map<string, Entry>();
  private readonly context: vscode.ExtensionContext;
  private readonly log: vscode.OutputChannel;
  private readonly resolveTitle?: (issueId: string) => Promise<string | undefined>;
  constructor(context: vscode.ExtensionContext, log: vscode.OutputChannel, options: PanelManagerOptions = {}) {
    this.context = context;
    this.log = log;
    this.resolveTitle = options.resolveTitle;
  }

  async open(route: RouteDescriptor, options: PanelOptions = {}): Promise<void> {
    const key = panelKey(route);
    const existing = this.entries.get(key);
    if (existing !== undefined) {
      void this.retitle(key, existing);
      existing.panel.reveal(existing.panel.viewColumn, options.activate === false);
      return;
    }

    const panel = vscode.window.createWebviewPanel(
      "multica.panel",
      panelTitle(route),
      {
        viewColumn: options.beside === true ? vscode.ViewColumn.Beside : vscode.ViewColumn.Active,
        preserveFocus: options.activate === false,
      },
      {
        enableScripts: true,
        retainContextWhenHidden: true,
        localResourceRoots: [
          vscode.Uri.joinPath(this.context.extensionUri, "dist", "webview"),
        ],
      },
    );

    const relay = new Relay({
      serverUrl,
      workspaceSlug,
      token: () => readToken(this.context),
      log: (message) => this.log.appendLine(`${key}: ${message}`),
    });
    const entry: Entry = { panel, route, relay, disposables: [] };
    this.entries.set(key, entry);
    void this.retitle(key, entry);
    this.persist();

    panel.webview.html = renderWebviewHtml(
      panel.webview,
      this.context,
      await this.boot(route),
    );

    entry.disposables.push(
      panel.webview.onDidReceiveMessage((message: HostMessage) => {
        void this.onMessage(entry, message);
      }),
      panel.onDidDispose(() => {
        entry.relay.dispose();
        for (const disposable of entry.disposables) disposable.dispose();
        this.entries.delete(key);
        this.persist();
      }),
    );
  }

  /** Rebuild a tab VS Code revived after a reload. */
  async revive(panel: vscode.WebviewPanel, route: RouteDescriptor): Promise<void> {
    const key = panelKey(route);
    const relay = new Relay({
      serverUrl,
      workspaceSlug,
      token: () => readToken(this.context),
      log: (message) => this.log.appendLine(`${key}: ${message}`),
    });
    const entry: Entry = { panel, route, relay, disposables: [] };
    this.entries.set(key, entry);
    void this.retitle(key, entry);
    this.persist();

    panel.webview.html = renderWebviewHtml(
      panel.webview,
      this.context,
      await this.boot(route),
    );

    entry.disposables.push(
      panel.webview.onDidReceiveMessage((message: HostMessage) => {
        void this.onMessage(entry, message);
      }),
      panel.onDidDispose(() => {
        entry.relay.dispose();
        for (const disposable of entry.disposables) disposable.dispose();
        this.entries.delete(key);
        this.persist();
      }),
    );
  }

  /** The routes VS Code may revive, for the serializer. */
  routes(): RouteDescriptor[] {
    return [...this.entries.values()].map((entry) => entry.route);
  }

  /** Every open panel re-reads its boot payload (after sign-in or sign-out). */
  async reload(): Promise<void> {
    for (const entry of this.entries.values()) {
      entry.panel.webview.postMessage({
        kind: "boot",
        payload: await this.boot(entry.route),
      } satisfies WebviewMessage);
    }
  }

  /** Reopen the tabs the extension saved in global state. */
  async restore(): Promise<void> {
    const saved = this.context.globalState.get<RouteDescriptor[]>(OPEN_TABS_KEY) ?? [];
    for (const route of saved) {
      if (route.view === "issue" && typeof route.issueId !== "string") continue;
      await this.open(route, { activate: false });
    }
  }

  dispose(): void {
    for (const entry of this.entries.values()) {
      entry.relay.dispose();
      entry.panel.dispose();
    }
    this.entries.clear();
  }

  private async boot(route: RouteDescriptor): Promise<BootPayload> {
    const token = await readToken(this.context);
    return {
      route,
      serverUrl: serverUrl(),
      workspaceSlug: workspaceSlug(),
      storage: readStorage(this.context),
      signedIn: token !== null,
      version: String(
        (this.context.extension.packageJSON as { version?: string }).version ?? "0.0.0",
      ),
    };
  }

  private async retitle(key: string, entry: Entry): Promise<void> {
    if (entry.route.view !== "issue") return;
    if (this.resolveTitle === undefined) return;
    try {
      const title = await this.resolveTitle(entry.route.issueId);
      if (title === undefined) return;
      if (!this.entries.has(key)) return;
      entry.panel.title = `${entry.route.issueId} · ${title}`;
    } catch {
      // A title is decoration; a failed lookup keeps the raw key.
    }
  }

  private persist(): void {
    const routes = [...this.entries.values()].map((entry) => entry.route);
    void this.context.globalState.update(OPEN_TABS_KEY, routes);
  }

  private async onMessage(entry: Entry, message: HostMessage): Promise<void> {
    const post = (outgoing: WebviewMessage) => {
      void entry.panel.webview.postMessage(outgoing);
    };
    switch (message.kind) {
      case "ready":
        post({ kind: "boot", payload: await this.boot(entry.route) });
        return;
      case "http":
        await entry.relay.handleHttp(message, post);
        return;
      case "ws-connect":
        await entry.relay.connect(message, post);
        return;
      case "ws-send":
        entry.relay.send(message.id, message.data);
        return;
      case "ws-close":
        entry.relay.close(message.id);
        return;
      case "open-panel":
        await this.open(message.route, {
          activate: message.activate !== false,
        });
        return;
      case "open-external": {
        const uri = vscode.Uri.parse(message.url);
        if (!EXTERNAL_SCHEMES.has(uri.scheme.toLowerCase())) {
          this.log.appendLine(`refused external URL scheme: ${uri.scheme}`);
          return;
        }
        await vscode.env.openExternal(uri);
        return;
      }
      case "download":
        await this.download(entry, message.url, message.filename);
        return;
      case "storage-set":
        await writeStorage(this.context, message.key, message.value);
        return;
      case "storage-delete":
        await writeStorage(this.context, message.key, null);
        return;
      case "sign-in":
        await vscode.commands.executeCommand("multica.signIn");
        return;
      case "reload":
        entry.panel.dispose();
        await this.open(entry.route);
        return;
      case "notify":
        if (message.level === "error") {
          await vscode.window.showErrorMessage(message.message);
        } else if (message.level === "warning") {
          await vscode.window.showWarningMessage(message.message);
        } else {
          await vscode.window.showInformationMessage(message.message);
        }
        return;
    }
  }

  private async download(entry: Entry, url: string, filename: string): Promise<void> {
    try {
      const target = await vscode.window.showSaveDialog({
        defaultUri: vscode.Uri.file(path.join(os.homedir(), filename)),
      });
      if (target === undefined) return;
      const bytes = await entry.relay.fetchBytes(url);
      await fs.writeFile(target.fsPath, Buffer.from(bytes));
      await vscode.window.showInformationMessage(`Saved ${filename}`);
    } catch (error) {
      this.log.appendLine(`download failed: ${describe(error)}`);
      await vscode.window.showErrorMessage(`Download failed: ${describe(error)}`);
    }
  }
}
