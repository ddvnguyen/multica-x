/**
 * A sidebar host: one Multica webview view in one Activity Bar container.
 *
 * Work, Docs and Team each get their own container and host; the webview
 * shows the web's own space panel for that fixed area (`SpacePanelContent`
 * from `@multica/views/layout`, reached through `../fork` on the webview
 * half). A row click opens or focuses an editor tab through the shared
 * `PanelManager`; pressing an Activity Bar icon never opens a tab. The host
 * tells the side bar the active tab's route so it highlights the matching
 * row; switching tabs never switches the side bar.
 *
 * Host-side this module stays a fork consumer's host half: plain REST through
 * `./api`, no `@multica/*` import (the provenance gate forbids it). Space
 * routing lives in the webview, which already links the fork.
 */

import * as vscode from "vscode";
import type {
  BootPayload,
  HostMessage,
  RouteDescriptor,
  SidebarFixedArea,
  SidebarMessage,
  SidebarState,
  WebviewMessage,
} from "../shared/protocol";
import { getUnreadCount, listDecisions } from "./api";
import { readStorage, readToken, serverUrl, workspaceSlug, writeStorage } from "./config";
import { renderWebviewHtml } from "./html";
import { EXTERNAL_SCHEMES } from "./panels";
import { Relay } from "./relay";
import type { PanelManager } from "./panels";

/** View ids, one per Activity Bar container. */
export const SIDEBAR_VIEW_IDS: Record<SidebarFixedArea, string> = {
  work: "multica.workSidebar",
  docs: "multica.docsSidebar",
  team: "multica.teamSidebar",
};

/** Global-state key for a side bar's own state; global so folder switches keep it. */
export function sidebarStateKey(area: SidebarFixedArea): string {
  return `multica.sidebarState.${area}`;
}

/** The host tells the side bar which tab is active; the side bar never navigates itself. */
export type ActiveTab = { route: RouteDescriptor; slug: string } | null;

interface SidebarHostOptions {
  panels: () => PanelManager | undefined;
  /** Share one upstream socket between the panels and every side bar. */
  relay?: Relay;
}

function stateOf(
  context: vscode.ExtensionContext,
  area: SidebarFixedArea,
): SidebarState {
  const saved = context.globalState.get<SidebarState>(sidebarStateKey(area));
  return { collapsed: saved?.collapsed ?? {} };
}

export class SidebarHost implements vscode.Disposable {
  private view: vscode.WebviewView | undefined;
  private readonly area: SidebarFixedArea;
  private readonly disposables: vscode.Disposable[] = [];
  private readonly context: vscode.ExtensionContext;
  private readonly relay: Relay;
  private readonly log: (message: string) => void;
  private readonly panels: () => PanelManager | undefined;
  private unread = 0;
  private pendingDecisions = 0;
  private readonly namespace: string;

  constructor(
    context: vscode.ExtensionContext,
    area: SidebarFixedArea,
    log: (message: string) => void,
    options: SidebarHostOptions,
  ) {
    this.area = area;
    this.context = context;
    this.relay =
      options.relay ??
      new Relay({
        serverUrl,
        workspaceSlug,
        token: () => readToken(this.context),
        log,
      });
    this.log = log;
    this.panels = options.panels;
    this.namespace = `sidebar-${area}:`;
  }

  /** The fixed area this host serves. */
  fixedArea(): SidebarFixedArea {
    return this.area;
  }

  register(): this {
    const provider: vscode.WebviewViewProvider = {
      resolveWebviewView: (view) => {
        this.view = view;
        view.webview.options = {
          enableScripts: true,
          localResourceRoots: [
            vscode.Uri.joinPath(this.context.extensionUri, "dist", "webview"),
          ],
        };
        // One listener per view: the old per-render subscription stacked a
        // duplicate handler on every `ready` and ran each row click twice.
        view.webview.onDidReceiveMessage((message: HostMessage | SidebarMessage) => {
          void this.onMessage(message);
        });
        void this.render();
        this.disposables.push(
          view.onDidDispose(() => {
            if (this.view === view) this.view = undefined;
          }),
        );
      },
    };
    const registration = vscode.window.registerWebviewViewProvider(
      SIDEBAR_VIEW_IDS[this.area],
      provider,
      { webviewOptions: { retainContextWhenHidden: true } },
    );
    this.disposables.push(registration);
    return this;
  }

  /**
   * The side bar's badge: unread inbox + pending decisions, cleared when signed out.
   * Only the Work side bar carries a badge. Counts are stored on every refresh
   * and painted when the view resolves; the Activity Bar badge appears on
   * first open, not before.
   */
  setBadge(unread: number, pendingDecisions: number): void {
    this.unread = unread;
    this.pendingDecisions = pendingDecisions;
    this.paintBadge();
  }

  /** Tell the side bar which editor tab is active; it highlights that row. */
  setActiveTab(active: ActiveTab): void {
    void this.post({
      kind: "active-tab",
      route: active?.route ?? null,
      slug: active?.slug ?? "",
    });
  }

  /** Persist one panel section's open/closed state; called from the webview. */
  async setCollapsed(section: string, collapsed: boolean): Promise<void> {
    const state = stateOf(this.context, this.area);
    state.collapsed[section] = collapsed;
    await this.context.globalState.update(sidebarStateKey(this.area), state);
    void this.post({ kind: "collapsed", section, collapsed });
  }

  dispose(): void {
    for (const disposable of this.disposables) disposable.dispose();
    this.disposables.length = 0;
    // The relay is shared with the panels (owned by `activate`): dropping
    // the namespace unsubscribes the side bar without closing live tabs.
    this.relay.detach(this.namespace);
    this.view = undefined;
  }

  private paintBadge(): void {
    // Only Work carries a badge; Docs and Team never show one.
    if (this.area !== "work") return;
    const view = this.view;
    if (view === undefined) return;
    const total = this.unread + this.pendingDecisions;
    if (total > 0) {
      view.badge = {
        value: total,
        tooltip: `${this.unread} unread · ${this.pendingDecisions} pending decisions`,
      };
      return;
    }
    // Clearing a badge the view API never gave still goes through the
    // assignment path: the mock (and older hosts) may not define the field,
    // so an explicit clear keeps `setBadge(0, 0)` idempotent there too.
    if ("badge" in view) view.badge = undefined;
  }

  private async render(): Promise<void> {
    const view = this.view;
    if (view === undefined) return;
    const state = stateOf(this.context, this.area);
    const boot = await this.boot(state);
    // The view may have disposed while the boot payload resolved; dropping
    // the frame beats writing HTML into a dead view.
    if (this.view !== view) return;
    view.webview.html = renderWebviewHtml(
      view.webview,
      this.context,
      boot,
      "sidebar.html",
    );
    this.paintBadge();
  }

  private async boot(state: SidebarState): Promise<BootPayload> {
    const token = await readToken(this.context);
    const manager = this.panels();
    const active = typeof manager?.activeRoute === "function" ? (manager.activeRoute() ?? null) : null;
    return {
      route: active ?? { view: "board" },
      serverUrl: serverUrl(),
      workspaceSlug: workspaceSlug(),
      storage: readStorage(this.context),
      signedIn: token !== null,
      version: "0.0.0",
      sidebar: {
        area: this.area,
        collapsed: state.collapsed,
        activeRoute: active,
        activeSlug: active === null ? "" : workspaceSlug(),
      },
    };
  }

  /** Push the current sign-in/config state into an open side bar. */
  async refresh(): Promise<void> {
    if (this.view === undefined) return;
    await this.render();
  }

  /**
   * The webview's network half: the same bridge protocol the panels speak
   * (HTTP + sockets through the host's relay, which owns the token), plus
   * the side bar's own row messages. Namespaced per area so the shared
   * upstream socket fans frames to each side bar apart from every tab.
   */
  private async onMessage(message: HostMessage | SidebarMessage): Promise<void> {
    const post = (outgoing: WebviewMessage): void => {
      void this.view?.webview.postMessage(outgoing);
    };
    switch (message.kind) {
      case "ready":
        await this.render();
        return;
      case "http":
        await this.relay.handleHttp(message, post);
        return;
      case "ws-connect":
        await this.relay.connect(message, post, this.namespace);
        return;
      case "ws-send":
        this.relay.send(message.id, message.data, this.namespace);
        return;
      case "ws-close":
        this.relay.close(message.id, this.namespace);
        return;
      case "sidebar-set-collapsed":
        await this.setCollapsed(message.section, message.collapsed);
        return;
      case "sidebar-open-route":
        await this.panels()?.open(message.route, { activate: true });
        return;
      case "sidebar-reload":
        await this.render();
        return;
      case "open-external": {
        const uri = vscode.Uri.parse(message.url);
        if (!EXTERNAL_SCHEMES.has(uri.scheme.toLowerCase())) {
          this.log(`sidebar: refused external URL scheme: ${uri.scheme}`);
          return;
        }
        await vscode.env.openExternal(uri);
        return;
      }
      case "storage-set":
        await writeStorage(this.context, message.key, message.value);
        return;
      case "storage-delete":
        await writeStorage(this.context, message.key, null);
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
      case "download":
      case "sign-in":
      case "reload":
      case "open-panel": {
        this.log(`sidebar: ignored message ${message.kind}`);
        return;
      }
    }
  }

  private async post(
    message:
      | { kind: "active-tab"; route: RouteDescriptor | null; slug: string }
      | { kind: "collapsed"; section: string; collapsed: boolean },
  ): Promise<void> {
    if (this.view === undefined) return;
    await this.view.webview.postMessage(message);
  }
}

/** Refresh the Work badge from the server counts; also feeds the status bar. */
export async function refreshBadges(
  context: vscode.ExtensionContext,
  workSidebar: SidebarHost | undefined,
): Promise<{ unread: number; pending: number; ok: boolean }> {
  let unread = 0;
  let pending = 0;
  let unreadOk = false;
  let decisionsOk = false;
  try {
    unread = await getUnreadCount(context);
    unreadOk = true;
  } catch {
    // A failed count clears the badge rather than showing a stale number.
  }
  try {
    const decisions = await listDecisions(context);
    pending = decisions.pending_count;
    decisionsOk = true;
  } catch {
    // Same: failures clear, never freeze.
  }
  workSidebar?.setBadge(unread, pending);
  return { unread, pending, ok: unreadOk || decisionsOk };
}
