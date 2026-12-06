import * as vscode from "vscode";
import { BOARD_ROUTE, issueTabTitle, parseRoute } from "../shared/routes";
import type { RouteDescriptor, SidebarFixedArea } from "../shared/protocol";
import { SECRET_KEY, readToken, serverUrl, workspaceSlug } from "./config";
import { Relay } from "./relay";
import { getIssue } from "./api";
import { PanelManager } from "./panels";
import { SharedSocket } from "./shared-socket";
import { SidebarHost, refreshBadges } from "./sidebar";
import { createIssue, searchIssues } from "./api";
import { updateServer } from "./update";

/**
 * Multica inside VS Code.
 *
 * The extension is a thin host: it owns the token, the relay and the panel
 * lifecycle. Every pixel comes from `@multica/views`, the same components the
 * web and desktop apps render, so a change to a page reaches all three. The
 * side bar shows the web's own space panels, the status bar item and the
 * quick picks are plain host code that read through the host API client and
 * refresh off the shared socket.
 */

let panels: PanelManager | undefined;
let socket: SharedSocket | undefined;
let sidebars: SidebarHost[] = [];
let statusItem: vscode.StatusBarItem | undefined;
let badgeCounts = { unread: 0, pending: 0 };
let signedIn = true;

const SINGLETON_COMMANDS: Array<{ command: string; route: RouteDescriptor }> = [
  { command: "multica.openBoard", route: BOARD_ROUTE },
  { command: "multica.openInbox", route: { view: "inbox" } },
  { command: "multica.openDecisions", route: { view: "decisions" } },
  { command: "multica.openMyIssues", route: { view: "my-issues" } },
  // M-741 slice 2: pages with no side-bar row of their own open from the
  // Command Palette as one tab per page.
  { command: "multica.openChat", route: { view: "page", path: "chat" } },
  { command: "multica.openProjects", route: { view: "page", path: "projects" } },
  { command: "multica.openAgents", route: { view: "page", path: "agents" } },
  { command: "multica.openSquads", route: { view: "page", path: "squads" } },
  { command: "multica.openSkills", route: { view: "page", path: "skills" } },
  { command: "multica.openRuntimes", route: { view: "page", path: "runtimes" } },
  { command: "multica.openDocs", route: { view: "page", path: "docs" } },
  { command: "multica.openAutopilots", route: { view: "page", path: "autopilots" } },
  { command: "multica.openApps", route: { view: "page", path: "apps" } },
];

const SIDEBAR_AREAS: SidebarFixedArea[] = ["work", "docs", "team"];

export function activate(context: vscode.ExtensionContext): void {
  const log = vscode.window.createOutputChannel("Multica");
  socket = new SharedSocket({
    getContext: () => context,
    log: (message) => log.appendLine(message),
  });
  // Highlight only: every side bar shows the active tab's route so the
  // matching row lights up. Switching tabs never switches a side bar —
  // each Activity Bar icon keeps its own fixed panel.
  const reportActiveTab = (): void => {
    const manager = panels;
    if (manager === undefined) return;
    const active = manager.activeRoute();
    for (const bar of sidebars) {
      bar.setActiveTab(active === null ? null : { route: active, slug: workspaceSlug() });
    }
  };
  // One upstream socket for every panel and every side bar: bridge ids are
  // namespaced per surface, so frames fan out apart from tabs and areas.
  const relay = new Relay({
    serverUrl,
    workspaceSlug,
    token: () => readToken(context),
    log: (message) => log.appendLine(message),
  });
  const manager = new PanelManager(context, log, {
    resolveTitle: (issueId) => resolveIssueTitle(context, issueId),
    relay,
    onActiveChange: () => reportActiveTab(),
  });
  panels = manager;
  sidebars = SIDEBAR_AREAS.map(
    (area) =>
      new SidebarHost(context, area, (message) => log.appendLine(message), {
        panels: () => panels,
        relay,
      }),
  );
  statusItem = vscode.window.createStatusBarItem(
    vscode.StatusBarAlignment.Left,
    100,
  );
  statusItem.command = "multica.openInbox";
  statusItem.name = "Multica";
  paintStatus(statusItem);
  statusItem.show();

  const workSidebar = sidebars[0];
  const refreshShell = (): void => {
    void manager.reload();
    for (const bar of sidebars) void bar.refresh();
    void socket?.refresh();
    void refreshBadges(context, workSidebar).then(paintStatusFromCounts, paintStatusFromCounts);
  };

  context.subscriptions.push(
    log,
    manager,
    ...sidebars,
    socket,
    ...(statusItem !== undefined ? [statusItem] : []),
    vscode.workspace.onDidChangeConfiguration((event) => {
      if (event.affectsConfiguration("multica")) refreshShell();
    }),
    vscode.commands.registerCommand(
      "multica.openRoute",
      (route: RouteDescriptor) => {
        void manager.open(route);
        reportActiveTab();
      },
    ),
    ...SINGLETON_COMMANDS.map(({ command, route }) =>
      vscode.commands.registerCommand(command, () => {
        void manager.open(route);
        reportActiveTab();
      }),
    ),
    vscode.commands.registerCommand("multica.openSettings", () => {
      // M-741 slice 2: the gear in each side-bar header opens the web's own
      // settings page, with its menu, as a tab.
      void manager.open({ view: "page", path: "settings" });
      reportActiveTab();
    }),
    vscode.commands.registerCommand("multica.openIssue", async () => {
      const value = await vscode.window.showInputBox({
        title: "Open Multica issue",
        prompt: "Issue key or Multica URL",
        placeHolder: "M-719",
        ignoreFocusOut: true,
      });
      if (value === undefined) return;
      const route = issueRoute(value);
      if (route === null) {
        await vscode.window.showErrorMessage(`Not a Multica issue: ${value}`);
        return;
      }
      await manager.open(route);
      reportActiveTab();
    }),
    vscode.commands.registerCommand("multica.searchIssues", async () => {
      const query = await vscode.window.showInputBox({
        title: "Search Multica issues",
        prompt: "Title, key, or words",
        ignoreFocusOut: true,
      });
      if (query === undefined || query.trim() === "") return;
      let matches;
      try {
        matches = await searchIssues(context, query);
      } catch (error) {
        await vscode.window.showErrorMessage(
          error instanceof Error ? error.message : String(error),
        );
        return;
      }
      if (matches.length === 0) {
        await vscode.window.showInformationMessage("No Multica issues match.");
        return;
      }
      const picked = await vscode.window.showQuickPick(
        matches.map((issue) => ({
          label: issueTabTitle(issue.identifier, issue.title),
          description: issue.status,
          issue,
        })),
        { title: "Multica issues", ignoreFocusOut: true },
      );
      if (picked === undefined) return;
      const route = { view: "issue", issueId: picked.issue.identifier } as const;
      await manager.open(route);
      reportActiveTab();
    }),
    vscode.commands.registerCommand("multica.createIssue", async () => {
      const title = await vscode.window.showInputBox({
        title: "New Multica issue",
        prompt: "Title",
        ignoreFocusOut: true,
      });
      if (title === undefined || title.trim() === "") return;
      try {
        const issue = await createIssue(context, title.trim());
        const route = { view: "issue", issueId: issue.identifier } as const;
        await manager.open(route);
        reportActiveTab();
        refreshShell();
      } catch (error) {
        await vscode.window.showErrorMessage(
          error instanceof Error ? error.message : String(error),
        );
      }
    }),
    vscode.commands.registerCommand("multica.signIn", async () => {
      const token = await vscode.window.showInputBox({
        title: "Multica personal access token",
        prompt: "Stored in VS Code SecretStorage; never sent to a panel.",
        password: true,
        ignoreFocusOut: true,
      });
      if (token === undefined || token.trim() === "") return;
      await context.secrets.store(SECRET_KEY, token.trim());
      refreshShell();
      await vscode.window.showInformationMessage("Multica signed in.");
    }),
    vscode.commands.registerCommand("multica.signOut", async () => {
      await context.secrets.delete(SECRET_KEY);
      refreshShell();
      await vscode.window.showInformationMessage("Multica signed out.");
    }),
    vscode.commands.registerCommand("multica.updateServer", () =>
      updateServer(log),
    ),
  );

  if (vscode.window.registerWebviewPanelSerializer !== undefined) {
    context.subscriptions.push(
      vscode.window.registerWebviewPanelSerializer("multica.panel", {
        deserializeWebviewPanel: (panel, state) => {
          const route = (state as { route?: RouteDescriptor } | undefined)?.route;
          return manager.revive(panel, route ?? BOARD_ROUTE);
        },
      }),
    );
  }

  for (const bar of sidebars) bar.register();
  // The serializer owns reload revival: VS Code rebuilds those tabs itself
  // and `revive()` attaches them. `restore()` is the folder-switch path. Run
  // it only when the window holds no Multica tab yet, so serializer revival
  // and a global restore never open the same tab twice.
  if (!hasMulticaTabs()) {
    void manager.restore();
  }
  // Highlight only: PanelManager reports the route of the tab the user
  // touched (view-state events), so the side bars highlight the matching
  // row. The tab-group listener covers tabs the manager never opened.
  reportActiveTab();
  context.subscriptions.push(
    vscode.window.onDidChangeActiveTextEditor(() => reportActiveTab()),
  );
  if (vscode.window.tabGroups?.onDidChangeTabs !== undefined) {
    context.subscriptions.push(vscode.window.tabGroups.onDidChangeTabs(() => reportActiveTab()));
  }
  void socket.refresh();
  void refreshBadges(context, workSidebar).then(paintStatusFromCounts, paintStatusFromCounts);
}

/** True when VS Code already rebuilt a Multica tab (reload path). */
export function hasMulticaTabs(): boolean {
  try {
    const groups = vscode.window.tabGroups;
    const tabs = groups?.all?.flatMap((group) => group.tabs) ?? [];
    // The runtime reports a webview tab as `mainThreadWebview-<viewType>`
    // (verified in the code-server 4.146.0 bundle), not the bare viewType.
    return tabs.some((tab) => tab.input instanceof vscode.TabInputWebview &&
      tab.input.viewType.endsWith("multica.panel"));
  } catch {
    // `tabGroups` is unavailable in older hosts: run the restore instead of
    // silently opening nothing.
    return false;
  }
}

export function deactivate(): void {
  panels?.dispose();
  panels = undefined;
  socket = undefined;
  for (const bar of sidebars) bar.dispose();
  sidebars = [];
  statusItem = undefined;
}

function paintStatus(item: vscode.StatusBarItem | undefined): void {
  if (item === undefined) return;
  if (!signedIn) {
    item.text = "$(organization) Multica: sign in";
    item.tooltip = "Multica is not signed in";
    item.command = "multica.signIn";
    return;
  }
  item.command = "multica.openInbox";
  const { unread, pending } = badgeCounts;
  if (unread > 0 || pending > 0) {
    item.text = `$(inbox) Multica (${unread + pending})`;
    item.tooltip = `${unread} unread · ${pending} pending decisions`;
  } else {
    item.text = "$(inbox) Multica";
    item.tooltip = "Multica inbox";
  }
}

function paintStatusFromCounts(counts: { unread: number; pending: number; ok: boolean }): void {
  // Both counts failing means the token reads nothing: same signed-out
  // signal the trees used (all four lists failing).
  badgeCounts = { unread: counts.unread, pending: counts.pending };
  signedIn = counts.ok;
  paintStatus(statusItem);
}

/**
 * Read an issue out of what a person pastes: a bare key, a workspace path, or
 * a full Multica URL. `null` is anything else, which the command refuses rather
 * than opening a panel on a URL it cannot resolve.
 */
function issueRoute(value: string): { view: "issue"; issueId: string } | null {
  const trimmed = value.trim();
  const key = /^([A-Za-z][A-Za-z0-9]*-\d+)$/.exec(trimmed);
  if (key !== null && key[1] !== undefined) {
    return { view: "issue", issueId: key[1] };
  }

  const fromPath = parseRoute(trimmed.includes("://") ? new URL(trimmed).pathname : trimmed);
  return fromPath !== null && fromPath.view === "issue"
    ? { view: "issue", issueId: fromPath.issueId }
    : null;
}
/** An issue tab reads `M-123 · title` once the host knows the title. */
async function resolveIssueTitle(
  context: vscode.ExtensionContext,
  issueId: string,
): Promise<string | undefined> {
  try {
    const issue = await getIssue(context, issueId);
    return issue.title;
  } catch {
    return undefined;
  }
}

/** The active-tab route comes from `PanelManager.activeRoute`, not tab labels. */
