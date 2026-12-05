/**
 * The sidebar host: one Multica webview view in the Activity Bar container.
 *
 * The side bar is not a tab: it never navigates itself. It shows the web's
 * own space panel for the selected area (`SpacePanelContent` from
 * `@multica/views/layout`, reached through `../fork` on the webview half),
 * and every row click opens or focuses an editor tab through the shared
 * `PanelManager`. The host tells the side bar the active tab's route so it
 * can highlight that row and follow its area; pressing an area icon changes
 * only the side bar.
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
  SidebarMessage,
  SidebarState,
  WebviewMessage,
} from "../shared/protocol";
import { getUnreadCount, listDecisions } from "./api";
import { getIssue } from "./api";
import { readStorage, readToken, serverUrl, workspaceSlug, writeStorage } from "./config";
import { renderWebviewHtml } from "./html";
import { EXTERNAL_SCHEMES } from "./panels";
import { Relay } from "./relay";
import type { PanelManager } from "./panels";

/** The side bar's view id under the `multica` Activity Bar container. */
export const SIDEBAR_VIEW_ID = "multica.sidebar";

/** Global-state key for the side bar's own state; global so folder switches keep it. */
export const SIDEBAR_STATE_KEY = "multica.sidebarState";

/** Areas the side bar header offers (the web rail, minus Settings in this slice). */
export const SIDEBAR_AREAS = ["work", "docs", "team", "decisions", "autopilots"] as const;
export type SidebarArea = (typeof SIDEBAR_AREAS)[number];

/** The host tells the side bar which tab is active; the side bar never navigates itself. */
export type ActiveTab = { route: RouteDescriptor; slug: string } | null;

interface SidebarHostOptions {
  panels: () => PanelManager | undefined;
  /** Share one upstream socket between the panels and the side bar. */
  relay?: Relay;
}

/**
 * Resolve decision rows to `M-123 · title` labels. The server item carries no
 * identifier, only `issue_id`, so look it up once per row; failures keep the
 * raw row and the side bar still opens the tab.
 */
export async function resolveSidebarDecisionTitles(
  context: vscode.ExtensionContext,
  items: Array<{ issue_id: string; issue_title: string }>,
): Promise<Array<string | undefined>> {
  return Promise.all(
    items.map(async (item) => {
      try {
        const issue = await getIssue(context, item.issue_id);
        const identifier = issue.identifier.trim();
        if (identifier === "") return undefined;
        const title = issue.title?.trim();
        return title ? `${identifier} · ${title}` : identifier;
      } catch {
        return undefined;
      }
    }),
  );
}

function stateOf(context: vscode.ExtensionContext): SidebarState {
  const saved = context.globalState.get<SidebarState>(SIDEBAR_STATE_KEY);
  const areas: readonly string[] = SIDEBAR_AREAS;
  const area: SidebarArea =
    saved !== undefined && areas.includes(saved.area) ? (saved.area as SidebarArea) : "work";
  const collapsed = saved?.collapsed ?? {};
  return { area, collapsed };
}

function isSidebarArea(value: string): value is SidebarArea {
  const areas: readonly string[] = SIDEBAR_AREAS;
  return areas.includes(value);
}

export class SidebarHost implements vscode.Disposable {
  private view: vscode.WebviewView | undefined;
  private readonly disposables: vscode.Disposable[] = [];
  private readonly context: vscode.ExtensionContext;
  private readonly relay: Relay;
  private readonly log: (message: string) => void;
  private readonly panels: () => PanelManager | undefined;
  private unread = 0;
  private pendingDecisions = 0;

  constructor(
    context: vscode.ExtensionContext,
    log: (message: string) => void,
    options: SidebarHostOptions,
  ) {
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
      SIDEBAR_VIEW_ID,
      provider,
      { webviewOptions: { retainContextWhenHidden: true } },
    );
    this.disposables.push(registration);
    return this;
  }

  /**
   * The side bar's badge: unread inbox + pending decisions, cleared when signed out.
   * Counts are stored on every refresh and painted when the view resolves;
   * the Activity Bar badge appears on first open, not before.
   */
  setBadge(unread: number, pendingDecisions: number): void {
    this.unread = unread;
    this.pendingDecisions = pendingDecisions;
    this.paintBadge();
  }

  /** Tell the side bar which editor tab is active; it highlights that row and follows its area. */
  setActiveTab(active: ActiveTab): void {
    void this.post({
      kind: "active-tab",
      route: active?.route ?? null,
      slug: active?.slug ?? "",
    });
  }

  /** Persist the selected area; called from the area commands and from the webview. */
  async selectArea(area: string): Promise<void> {
    if (!isSidebarArea(area)) return;
    const state = stateOf(this.context);
    state.area = area;
    await this.context.globalState.update(SIDEBAR_STATE_KEY, state);
    try {
      await vscode.commands.executeCommand("setContext", "multica.sidebarArea", area);
    } catch {
      // Context keys are decoration: a failure keeps the outline icons.
    }
    await this.post({ kind: "area", area });
  }

  /** Persist one panel section's open/closed state; called from the webview. */
  async setCollapsed(section: string, collapsed: boolean): Promise<void> {
    const state = stateOf(this.context);
    state.collapsed[section] = collapsed;
    await this.context.globalState.update(SIDEBAR_STATE_KEY, state);
    void this.post({ kind: "collapsed", section, collapsed });
  }

  dispose(): void {
    for (const disposable of this.disposables) disposable.dispose();
    this.disposables.length = 0;
    // The relay is shared with the panels (owned by `activate`): dropping
    // the namespace unsubscribes the side bar without closing live tabs.
    this.relay.detach("sidebar:");
    this.view = undefined;
  }

  private paintBadge(): void {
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
    const state = stateOf(this.context);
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
        area: state.area,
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
   * the side bar's own row/area messages. Namespaced so the shared upstream
   * socket fans frames to the side bar apart from every tab.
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
        await this.relay.connect(message, post, "sidebar:");
        return;
      case "ws-send":
        this.relay.send(message.id, message.data, "sidebar:");
        return;
      case "ws-close":
        this.relay.close(message.id, "sidebar:");
        return;
      case "sidebar-select-area":
        await this.selectArea(message.area);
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
      | { kind: "area"; area: SidebarArea }
      | { kind: "active-tab"; route: RouteDescriptor | null; slug: string }
      | { kind: "collapsed"; section: string; collapsed: boolean },
  ): Promise<void> {
    if (this.view === undefined) return;
    await this.view.webview.postMessage(message);
  }
}

/** Refresh the sidebar badge from the server counts; also feeds the status bar. */
export async function refreshBadges(
  context: vscode.ExtensionContext,
  sidebar: SidebarHost | undefined,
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
  sidebar?.setBadge(unread, pending);
  return { unread, pending, ok: unreadOk || decisionsOk };
}
