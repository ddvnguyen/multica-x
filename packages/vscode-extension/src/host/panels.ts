import * as fs from "node:fs/promises";
import * as os from "node:os";
import * as path from "node:path";
import * as vscode from "vscode";
import type { BootPayload, HostMessage, RouteDescriptor, WebviewMessage } from "../shared/protocol";
import { panelKey, panelTitle } from "../shared/routes";
import { readStorage, readToken, serverUrl, workspaceSlug, writeStorage } from "./config";
import { getIssue } from "./api";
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

/** Only ordinary web and mail links may leave the editor; panels and the side bar share this gate. */
export const EXTERNAL_SCHEMES = new Set(["http", "https", "mailto"]);

/** Global-state key for the open tab list; global so folder switches keep it. */
export const OPEN_TABS_KEY = "multica.openTabs";

/**
 * Set once by `activate`: the host's file opener, so panels can open a file
 * path from an issue. Panels stay decoupled from the opener's imports.
 */
export type OpenFileHandler = (path: string, line?: number) => Promise<void>;


export interface PanelManagerOptions {
  /** Resolve an issue title for `M-123 · title` tab names. */
  resolveTitle?: (issueId: string) => Promise<string | undefined>;
  /** Share one upstream socket between every panel and the side bar. */
  relay?: Relay;
  /** Fired when another panel becomes the active tab (the side bar re-highlights). */
  onActiveChange?: () => void;
}
interface Entry {
  panel: vscode.WebviewPanel;
  route: RouteDescriptor;
  namespace: string;
  disposables: vscode.Disposable[];
}

export class PanelManager implements vscode.Disposable {
  static openFileHandler: OpenFileHandler | undefined;
  private readonly entries = new Map<string, Entry>();
  private readonly context: vscode.ExtensionContext;
  private readonly log: vscode.OutputChannel;
  private readonly relay: Relay;
  private readonly resolveTitle?: (issueId: string) => Promise<string | undefined>;
  private readonly onActiveChange?: () => void;
  private activeKey: string | null = null;
  private namespaces = 0;
  private restoring = false;
  private shuttingDown = false;
  constructor(context: vscode.ExtensionContext, log: vscode.OutputChannel, options: PanelManagerOptions = {}) {
    this.context = context;
    this.log = log;
    this.relay =
      options.relay ??
      new Relay({
        serverUrl,
        workspaceSlug,
        token: () => readToken(this.context),
        log: (message) => this.log.appendLine(message),
      });
    this.resolveTitle = options.resolveTitle;
    this.onActiveChange = options.onActiveChange;
  }

  /** The route of the editor tab the user last touched; the side bar highlights it. */
  activeRoute(): RouteDescriptor | null {
    const key = this.activeKey;
    if (key === null) return null;
    return this.entries.get(key)?.route ?? null;
  }

  async open(route: RouteDescriptor, options: PanelOptions = {}): Promise<void> {
    const canonical = await this.canonicalize(route);
    const key = panelKey(canonical);
    const existing = this.entries.get(key);
    if (existing !== undefined) {
      const changed =
        JSON.stringify(existing.route) !== JSON.stringify(canonical);
      existing.route = canonical;
      if (changed) {
        existing.panel.webview.postMessage({
          kind: "boot",
          payload: await this.boot(canonical),
        } satisfies WebviewMessage);
        this.persist();
      }
      void this.retitle(key, existing);
      existing.panel.reveal(existing.panel.viewColumn, options.activate === false);
      if (options.activate !== false) this.noteActive(key);
      return;
    }

    const panel = vscode.window.createWebviewPanel(
      "multica.panel",
      panelTitle(canonical),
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
    await this.attach(panel, canonical, key);
    if (options.activate !== false) this.noteActive(key);
  }

  /** Record a newly active tab and tell the side bar, only on change. */
  private noteActive(key: string): void {
    if (this.activeKey === key) return;
    this.activeKey = key;
    this.onActiveChange?.();
  }


  private async attach(
    panel: vscode.WebviewPanel,
    route: RouteDescriptor,
    key: string,
    record = true,
  ): Promise<void> {
    this.namespaces += 1;
    const namespace = `p${this.namespaces}:`;
    const entry: Entry = { panel, route, namespace, disposables: [] };
    this.entries.set(key, entry);
    void this.retitle(key, entry);
    // Revival reattaches tabs VS Code rebuilt from the saved list: persisting
    // one revived tab would overwrite that list with a subset. Only fresh
    // opens (and disposes) rewrite it.
    if (record) this.persist();

    panel.webview.html = renderWebviewHtml(
      panel.webview,
      this.context,
      await this.boot(route),
    );

    entry.disposables.push(
      panel.webview.onDidReceiveMessage((message: HostMessage) => {
        void this.onMessage(entry, message);
      }),
      panel.onDidChangeViewState((event) => {
        if (!event.webviewPanel.active) return;
        const changed = this.activeKey !== key;
        this.activeKey = key;
        if (changed) this.onActiveChange?.();
      }),
      panel.onDidDispose(() => {
        this.relay.detach(entry.namespace);
        for (const disposable of entry.disposables) disposable.dispose();
        const wasActive = this.activeKey === key;
        this.entries.delete(key);
        if (wasActive) {
          this.activeKey = null;
          this.onActiveChange?.();
        }
        this.persist();
      }),
    );
  }

  /** Rebuild a tab VS Code revived after a reload; skips global restore. */
  async revive(panel: vscode.WebviewPanel, route: RouteDescriptor): Promise<void> {
    const canonical = await this.canonicalize(route);
    const key = panelKey(canonical);
    // Reload activates on the panel event before the tabs exist, so the
    // skip-restore check in activate() misses and restore() opens the saved
    // list while the serializer revives the same tabs. One key holds one
    // panel: the restore path already booted the live one, so the revived
    // spare closes instead of orphaning it into a visible duplicate.
    if (this.entries.has(key)) {
      panel.dispose();
      return;
    }
    await this.attach(panel, canonical, key, false);
    // Revival is the tab coming back, not the user closing one: merge it
    // into the saved list so unrevived tabs stay saved when another tab
    // opens or closes and persists the live subset.
    this.persist();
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

  /**
   * Reopen the tabs the extension saved in global state. The serializer owns
   * reload revival (VS Code rebuilds those tabs itself); this is the folder
   * switch path, and a no-op while a restore is already running.
   */
  async restore(): Promise<void> {
    if (this.restoring || this.entries.size > 0) return;
    this.restoring = true;
    try {
      const saved = this.context.globalState.get<RouteDescriptor[]>(OPEN_TABS_KEY) ?? [];
      for (const route of saved) {
        if (route.view === "issue" && typeof route.issueId !== "string") continue;
        await this.open(route, { activate: false });
      }
    } finally {
      this.restoring = false;
    }
  }

  dispose(): void {
    this.shuttingDown = true;
    for (const entry of this.entries.values()) {
      this.relay.detach(entry.namespace);
      for (const disposable of entry.disposables) disposable.dispose();
      entry.panel.dispose();
    }
    this.entries.clear();
    // The relay may be shared with the side bar (injected by `activate`);
    // both are disposed on deactivate, so closing it here is the host's teardown.
    this.relay.dispose();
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

  /**
   * Resolve an issue to its identifier before keying: a UUID tab and a key
   * tab for the same issue share `panelKey`, so there is one tab per issue.
   */
  private async canonicalize(route: RouteDescriptor): Promise<RouteDescriptor> {
    if (route.view !== "issue") return route;
    if (/^[A-Za-z][A-Za-z0-9]*-\d+$/.test(route.issueId)) return route;
    // A UUID (older links, board payloads) must key the same panel as the
    // key: resolve to the identifier first, so there is one tab per issue.
    try {
      const issue = await getIssue(this.context, route.issueId);
      const identifier = issue.identifier.trim();
      if (identifier !== "") {
        // Rewriting the id must not drop the rest of the descriptor: a deep
        // link to one deliverable version is still that version after the
        // id becomes a key (M-741 slice 2 review).
        const canonical: RouteDescriptor = { view: "issue", issueId: identifier };
        if (route.deliverable !== undefined) canonical.deliverable = route.deliverable;
        if (route.query !== undefined) canonical.query = route.query;
        return canonical;
      }
    } catch {
      // A failed lookup keeps the raw id; the panel still opens.
    }
    return route;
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
    // Disposal during shutdown must not erase the list being restored.
    if (this.shuttingDown || this.restoring) return;
    // Union with the saved list: revived-but-hidden tabs are live tabs VS
    // Code has not handed back yet, and persisting the live subset alone
    // would drop them.
    const saved = this.context.globalState.get<RouteDescriptor[]>(OPEN_TABS_KEY) ?? [];
    const seen = new Set<string>();
    const routes: RouteDescriptor[] = [];
    for (const route of [...this.entries.values()].map((entry) => entry.route).concat(saved)) {
      const key = panelKey(route);
      if (seen.has(key)) continue;
      seen.add(key);
      routes.push(route);
    }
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
        await this.relay.handleHttp(message, post);
        return;
      case "ws-connect":
        await this.relay.connect(message, post, entry.namespace);
        return;
      case "ws-send":
        this.relay.send(message.id, message.data, entry.namespace);
        return;
      case "ws-close":
        this.relay.close(message.id, entry.namespace);
        return;
      case "route-change": {
        const changed =
          JSON.stringify(entry.route) !== JSON.stringify(message.route);
        entry.route = message.route;
        if (changed) {
          this.persist();
          this.onActiveChange?.();
        }
        return;
      }
      case "open-panel": {
        // A `replace` navigation hands this tab's place to the target: close
        // it first so the target opens where this one was, and the panel key
        // and title name the new page (M-741 slice 2 review).
        if (message.replace === true && panelKey(message.route) !== panelKey(entry.route)) {
          const source = panelKey(entry.route);
          this.entries.delete(source);
          this.relay.detach(entry.namespace);
          if (this.activeKey === source) {
            this.activeKey = null;
            this.onActiveChange?.();
          }
          entry.panel.dispose();
        }
        await this.open(message.route, {
          activate: message.activate !== false,
          beside: message.beside === true,
        });
        return;
      }
      case "open-file": {
        const openFile = PanelManager.openFileHandler;
        if (openFile !== undefined) {
          await openFile(message.path, message.line);
        } else {
          this.log.appendLine(`no open-file handler for ${message.path}`);
        }
        return;
      }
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

  private async download(_entry: Entry, url: string, filename: string): Promise<void> {
    try {
      const target = await vscode.window.showSaveDialog({
        defaultUri: vscode.Uri.file(path.join(os.homedir(), filename)),
      });
      if (target === undefined) return;
      const bytes = await this.relay.fetchBytes(url);
      await fs.writeFile(target.fsPath, Buffer.from(bytes));
      await vscode.window.showInformationMessage(`Saved ${filename}`);
    } catch (error) {
      this.log.appendLine(`download failed: ${describe(error)}`);
      await vscode.window.showErrorMessage(`Download failed: ${describe(error)}`);
    }
  }
}
