import * as vscode from "vscode";
import { BOARD_ROUTE, issueTabTitle, parseRoute } from "../shared/routes";
import type { RouteDescriptor } from "../shared/protocol";
import { SECRET_KEY, workspaceSlug } from "./config";
import { getIssue } from "./api";
import { PanelManager } from "./panels";
import { SharedSocket } from "./shared-socket";
import { SidebarHost, refreshBadges, type SidebarArea } from "./sidebar";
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
let sidebar: SidebarHost | undefined;
let statusItem: vscode.StatusBarItem | undefined;
let badgeCounts = { unread: 0, pending: 0 };
let signedIn = true;

const SINGLETON_COMMANDS: Array<{ command: string; route: RouteDescriptor }> = [
  { command: "multica.openBoard", route: BOARD_ROUTE },
  { command: "multica.openInbox", route: { view: "inbox" } },
  { command: "multica.openDecisions", route: { view: "decisions" } },
  { command: "multica.openMyIssues", route: { view: "my-issues" } },
];

const SIDEBAR_AREA_COMMANDS: Array<{ command: string; area: SidebarArea }> = [
  { command: "multica.sidebarWork", area: "work" },
  { command: "multica.sidebarDocs", area: "docs" },
  { command: "multica.sidebarTeam", area: "team" },
  { command: "multica.sidebarDecisions", area: "decisions" },
  { command: "multica.sidebarAutopilots", area: "autopilots" },
];

export function activate(context: vscode.ExtensionContext): void {
  const log = vscode.window.createOutputChannel("Multica");
  socket = new SharedSocket({
    getContext: () => context,
    log: (message) => log.appendLine(message),
  });
  const manager = new PanelManager(context, log, {
    resolveTitle: (issueId) => resolveIssueTitle(context, issueId),
  });
  panels = manager;
  const host = new SidebarHost(context, (message) => log.appendLine(message), {
    panels: () => panels,
  });
  sidebar = host;

  statusItem = vscode.window.createStatusBarItem(
    vscode.StatusBarAlignment.Left,
    100,
  );
  statusItem.command = "multica.openInbox";
  statusItem.name = "Multica";
  paintStatus(statusItem);
  statusItem.show();

  const refreshShell = (): void => {
    void manager.reload();
    void socket?.refresh();
    void refreshBadges(context, sidebar).then(paintStatusFromCounts, paintStatusFromCounts);
  };


  context.subscriptions.push(
    log,
    manager,
    host,
    socket,
    ...(statusItem !== undefined ? [statusItem] : []),
    vscode.workspace.onDidChangeConfiguration((event) => {
      if (event.affectsConfiguration("multica")) refreshShell();
    }),
    vscode.commands.registerCommand(
      "multica.openRoute",
      (route: RouteDescriptor) => {
        void manager.open(route);
        host.setActiveTab({ route, slug: workspaceSlug() });
      },
    ),
    ...SINGLETON_COMMANDS.map(({ command, route }) =>
      vscode.commands.registerCommand(command, () => {
        void manager.open(route);
        host.setActiveTab({ route, slug: workspaceSlug() });
      }),
    ),
    ...SIDEBAR_AREA_COMMANDS.map(({ command, area }) =>
      vscode.commands.registerCommand(command, () => {
        if (area === "decisions") {
          void manager.open({ view: "decisions" });
          return;
        }
        void host.selectArea(area);
      }),
    ),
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
      host.setActiveTab({ route, slug: workspaceSlug() });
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
      host.setActiveTab({ route, slug: workspaceSlug() });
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
        host.setActiveTab({ route, slug: workspaceSlug() });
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

  host.register();
  // The serializer owns reload revival: VS Code rebuilds those tabs itself
  // and `revive()` attaches them. `restore()` is the folder-switch path. Run
  // it only when the window holds no Multica tab yet, so serializer revival
  // and a global restore never open the same tab twice.
  if (!hasMulticaTabs()) {
    void manager.restore();
  }
  // The side bar follows the active tab: every tab change re-reports the
  // route, and the socket refreshes the badge live off any frame.
  context.subscriptions.push(
    vscode.window.onDidChangeActiveTextEditor(() => syncActiveTab(host)),
  );
  if (vscode.window.tabGroups?.onDidChangeTabs !== undefined) {
    context.subscriptions.push(vscode.window.tabGroups.onDidChangeTabs(() => syncActiveTab(host)));
  }
  if (socket !== undefined) {
    context.subscriptions.push(
      socket.onFrame(() => {
        void refreshBadges(context, sidebar).then(paintStatusFromCounts, paintStatusFromCounts);
      }),
      socket.onStatus((status) => {
        if (status === "connected") {
          void refreshBadges(context, sidebar).then(paintStatusFromCounts, paintStatusFromCounts);
        }
      }),
    );
  }
  syncActiveTab(host);
  void socket.refresh();
  void refreshBadges(context, sidebar).then(paintStatusFromCounts, paintStatusFromCounts);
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
  sidebar?.dispose();
  sidebar = undefined;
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

/**
 * Report the active editor tab's route to the side bar so it highlights that
 * row and follows its area. Multica tabs read `M-123 · title` or the route
 * tail; anything else clears the highlight.
 */
function syncActiveTab(host: SidebarHost): void {
  try {
    const tabs = vscode.window.tabGroups?.all?.flatMap((group) => group.tabs) ?? [];
    const active = tabs.find((tab) => tab.isActive === true);
    if (active === undefined || typeof active.label !== "string") {
      host.setActiveTab(null);
      return;
    }
    const slug = workspaceSlug();
    const bare = active.label.startsWith("Multica ") ? active.label.slice("Multica ".length) : active.label;
    const issueKey = /^([A-Za-z][A-Za-z0-9]*-\d+)\b/.exec(bare);
    if (issueKey?.[1] !== undefined) {
      host.setActiveTab({ route: { view: "issue", issueId: issueKey[1] }, slug });
      return;
    }
    const route = parseRoute(bare.startsWith("/") ? bare : `/${slug}/${bare}`);
    if (route !== null) {
      host.setActiveTab({ route, slug });
      return;
    }
    // Tab titles carry the human name, not the route: match the tail.
    const tail = bare.toLowerCase().replace(/^multica\s+/, "");
    const singleton = (
      [
        ["board", BOARD_ROUTE],
        ["inbox", { view: "inbox" }],
        ["decisions", { view: "decisions" }],
        ["my issues", { view: "my-issues" }],
        ["my-issues", { view: "my-issues" }],
      ] as const
    ).find(([name]) => tail.includes(name));
    host.setActiveTab(singleton === undefined ? null : { route: singleton[1], slug });
  } catch {
    host.setActiveTab(null);
  }
}
