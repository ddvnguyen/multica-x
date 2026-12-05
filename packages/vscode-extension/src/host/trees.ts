import * as vscode from "vscode";
import type { RouteDescriptor } from "../shared/protocol";
import { issueTabTitle, panelKey } from "../shared/routes";
import {
  getIssue,
  getUnreadCount,
  listDecisions,
  type HostDecisionItem,
  listInbox,
  listMyIssues,
  type HostInboxItem,
  type HostIssueSummary,
} from "./api";
import type { SharedSocket } from "./shared-socket";

/**
 * The native shell: an Activity Bar container with three trees.
 *
 * The panels render the full pages; the trees are a map, not a second client.
 * They show a snapshot — unread rows, pending decisions, my issues by status,
 * and links to the singleton pages — and opening anything focuses the panel
 * for it. Data comes from the host API client; liveness comes from the shared
 * socket (any frame refreshes) plus a refresh on config or sign-in changes.
 */

/** One row in a tree: a section header, a link, or an issue. */
export type ShellNode =
  | { kind: "section"; id: string; label: string }
  | { kind: "link"; label: string; route: RouteDescriptor; icon?: string }
  | {
      kind: "issue";
      label: string;
      description?: string;
      route: RouteDescriptor;
      read?: boolean;
    };

const SECTION_CHILDREN: Record<string, ShellNode[]> = {
  needs: [
    { kind: "link", label: "Inbox", route: { view: "inbox" }, icon: "inbox" },
    {
      kind: "link",
      label: "Decisions",
      route: { view: "decisions" },
      icon: "comment-discussion",
    },
  ],
  go: [
    { kind: "link", label: "Board", route: { view: "board" }, icon: "kanban" },
    { kind: "link", label: "My issues", route: { view: "my-issues" }, icon: "issues" },
    { kind: "link", label: "Inbox", route: { view: "inbox" }, icon: "inbox" },
    {
      kind: "link",
      label: "Decisions",
      route: { view: "decisions" },
      icon: "comment-discussion",
    },
  ],
};

function toIssueNode(
  identifier: string,
  title: string,
  options?: { description?: string; read?: boolean },
): ShellNode {
  return {
    kind: "issue",
    label: issueTabTitle(identifier, title),
    description: options?.description,
    route: { view: "issue", issueId: identifier },
    read: options?.read,
  };
}

export class ShellTrees implements vscode.Disposable {
  private readonly needs = new ShellProvider("needs");
  private readonly mine = new ShellProvider("mine");
  private readonly go = new ShellProvider("go");
  private needsView: vscode.TreeView<ShellNode> | undefined;
  private mineView: vscode.TreeView<ShellNode> | undefined;
  private goView: vscode.TreeView<ShellNode> | undefined;
  private timer: ReturnType<typeof setInterval> | null = null;
  private readonly disposables: vscode.Disposable[] = [];
  private signedIn = false;
  private unread = 0;
  private pendingDecisions = 0;

  constructor(
    private readonly context: vscode.ExtensionContext,
    private readonly socket: SharedSocket,
  ) {}

  register(): void {
    this.needsView = vscode.window.createTreeView("multica.needs", {
      treeDataProvider: this.needs,
    });
    this.mineView = vscode.window.createTreeView("multica.mine", {
      treeDataProvider: this.mine,
    });
    this.goView = vscode.window.createTreeView("multica.goto", {
      treeDataProvider: this.go,
    });
    this.disposables.push(
      this.needsView,
      this.mineView,
      this.goView,
      this.socket.onFrame(() => void this.refresh({ live: true })),
      this.socket.onStatus((status) => {
        if (status === "connected") void this.refresh({ live: true });
      }),
    );
    // A cheap poll keeps the trees honest when the socket drops; the socket
    // refreshes them the moment it reconnects.
    this.timer = setInterval(() => void this.refresh({ live: false }), 120_000);
    void this.refresh({ live: false });
  }

  /** Re-read the trees: after sign-in, a config change, or a socket event. */
  async refresh(_options?: { live?: boolean }): Promise<void> {
    const snapshot = await this.readSnapshot();
    this.signedIn = snapshot.signedIn;
    this.unread = snapshot.unread;
    this.pendingDecisions = snapshot.pendingDecisions;
    this.needs.setRoots(snapshot.needs);
    this.mine.setRoots(snapshot.mine);
    this.go.setRoots(snapshot.go);
    this.paintBadges();
  }

  getUnread(): number {
    return this.unread;
  }

  getPendingDecisions(): number {
    return this.pendingDecisions;
  }

  isSignedIn(): boolean {
    return this.signedIn;
  }

  dispose(): void {
    if (this.timer !== null) {
      clearInterval(this.timer);
      this.timer = null;
    }
    for (const disposable of this.disposables) disposable.dispose();
    this.disposables.length = 0;
    this.needsView = undefined;
    this.mineView = undefined;
    this.goView = undefined;
  }

  private paintBadges(): void {
    if (this.needsView === undefined) return;
    this.needsView.badge =
      this.unread > 0 || this.pendingDecisions > 0
        ? {
            value: this.unread + this.pendingDecisions,
            tooltip: `${this.unread} unread · ${this.pendingDecisions} pending decisions`,
          }
        : undefined;
  }

  private async readSnapshot(): Promise<{
    signedIn: boolean;
    unread: number;
    pendingDecisions: number;
    needs: ShellNode[];
    mine: ShellNode[];
    go: ShellNode[];
  }> {
    const go = SECTION_CHILDREN.go ?? [];
    const sectionNeeds = SECTION_CHILDREN.needs ?? [];
    const [inboxResult, unreadResult, decisionsResult, mineResult] =
      await Promise.allSettled([
        listInbox(this.context),
        getUnreadCount(this.context),
        listDecisions(this.context, "pending"),
        listMyIssues(this.context),
      ]);
    const inbox = inboxResult.status === "fulfilled" ? inboxResult.value : null;
    const unread =
      unreadResult.status === "fulfilled" ? unreadResult.value : null;
    const decisions =
      decisionsResult.status === "fulfilled" ? decisionsResult.value : null;
    const mine = mineResult.status === "fulfilled" ? mineResult.value : null;
    // Signed in means the token reads something: one failed list must
    // neither blank the others nor flip the status bar to "sign in". All
    // four need the token, so all four failing is the signed-out signal.
    if (inbox === null && unread === null && decisions === null && mine === null) {
      return {
        signedIn: false,
        unread: 0,
        pendingDecisions: 0,
        needs: sectionNeeds,
        mine: [],
        go,
      };
    }
    let needs = sectionNeeds;
    let mineNodes: ShellNode[] = [];
    if (inbox !== null) {
      // Same shape as the app list: skip archived/snoozed, one row per
      // issue, so the Needs me rows match the Inbox panel (148, not 718).
      needs = [...needs, ...visibleInboxRows(inbox).slice(0, 10).map((item) => toInboxNode(item))];
    }
    let pendingDecisions = 0;
    if (decisions !== null) {
      // The server's pending_count is authoritative: the page only carries
      // the first window, so counting rows undercounts the queue.
      pendingDecisions = decisions.pending_count;
      const resolved = await resolveDecisionRows(
        this.context,
        decisions.items.slice(0, 10),
      );
      needs = [
        ...needs,
        ...decisions.items
          .slice(0, 10)
          .map((item, index) => toDecisionNode(item, resolved[index])),
      ];
    }
    if (mine !== null) mineNodes = groupMine(mine);
    return {
      signedIn: true,
      unread: unread ?? 0,
      pendingDecisions,
      needs,
      mine: mineNodes,
      go,
    };
  }
}

/** The rows the app list shows: visible, one per issue, newest first. */
export function visibleInboxRows(items: HostInboxItem[]): HostInboxItem[] {
  const now = Date.now();
  const groups = new Map<string, HostInboxItem[]>();
  for (const item of items) {
    // Mirrors deduplicateInboxItems (core/inbox/queries.ts): archived rows
    // and rows snoozed past now never render; the rest group by issue.
    if (item.archived || snoozedPast(item, now)) continue;
    const key = item.issue_id ?? item.id;
    const group = groups.get(key);
    if (group !== undefined) group.push(item);
    else groups.set(key, [item]);
  }
  const newest = (group: HostInboxItem[]): HostInboxItem =>
    group.sort((a, b) => +new Date(b.created_at) - +new Date(a.created_at))[0] as HostInboxItem;
  return [...groups.values()].map(newest).sort((a, b) => +new Date(b.created_at) - +new Date(a.created_at));
}

function snoozedPast(item: HostInboxItem, now: number): boolean {
  const until = item.snoozed_until;
  if (until === null || until === undefined) return false;
  const at = new Date(until).getTime();
  return Number.isFinite(at) && at > now;
}

function toInboxNode(item: HostInboxItem): ShellNode {
  const identifier = item.issue_identifier ?? item.issue_id;
  if (identifier === null || identifier === undefined) {
    return {
      kind: "link",
      label: item.title,
      route: { view: "inbox" },
      icon: "mail",
    };
  }
  return toIssueNode(identifier, item.title, { read: item.read });
}

function toDecisionNode(item: HostDecisionItem, resolved?: { identifier: string; title: string }): ShellNode {
  // The server row carries no identifier (issue_id is a UUID): callers
  // resolve it in readSnapshot, so the row reads "M-123 · title" like the
  // app instead of a raw UUID.
  const identifier = resolved?.identifier ?? item.issue_id;
  const title = resolved?.title ?? item.issue_title;
  return {
    kind: "issue",
    label: issueTabTitle(identifier, title),
    description: item.kind,
    route: { view: "issue", issueId: identifier },
    read: item.status !== "pending",
  };
}

/** Resolve decision rows to keys/titles; failures keep the raw row. */
export async function resolveDecisionRows(
  context: vscode.ExtensionContext,
  items: HostDecisionItem[],
): Promise<Array<{ identifier: string; title: string } | undefined>> {
  return Promise.all(
    items.map(async (item) => {
      if (/^[A-Za-z][A-Za-z0-9]*-\d+$/.test(item.issue_id)) {
        return { identifier: item.issue_id, title: item.issue_title };
      }
      try {
        const issue = await getIssue(context, item.issue_id);
        return { identifier: issue.identifier, title: issue.title };
      } catch {
        return undefined;
      }
    }),
  );
}

function groupMine(issues: HostIssueSummary[]): ShellNode[] {
  if (issues.length === 0) return [];
  const groups = new Map<string, HostIssueSummary[]>();
  for (const issue of issues) {
    const key = issue.status;
    const bucket = groups.get(key);
    if (bucket === undefined) groups.set(key, [issue]);
    else bucket.push(issue);
  }
  const order = ["in_progress", "todo", "backlog", "in_review", "blocked", "done"];
  const keys = [...groups.keys()].sort((a, b) => {
    const ai = order.indexOf(a);
    const bi = order.indexOf(b);
    if (ai === -1 && bi === -1) return a.localeCompare(b);
    if (ai === -1) return 1;
    if (bi === -1) return -1;
    return ai - bi;
  });
  const nodes: ShellNode[] = [];
  for (const status of keys) {
    const bucket = groups.get(status) ?? [];
    nodes.push({
      kind: "section",
      id: `mine:${status}`,
      label: `${status} (${bucket.length})`,
    });
    for (const issue of bucket.slice(0, 20)) {
      nodes.push(toIssueNode(issue.identifier, issue.title));
    }
  }
  return nodes;
}

/** Resolve an issue title for tab naming; failures keep the raw key. */
export async function resolveIssueTitle(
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

class ShellProvider implements vscode.TreeDataProvider<ShellNode> {
  private roots: ShellNode[] = [];
  private readonly change = new vscode.EventEmitter<void>();

  readonly onDidChangeTreeData: vscode.Event<void> = this.change.event;

  constructor(private readonly section: string) {}

  setRoots(roots: ShellNode[]): void {
    this.roots = roots;
    this.change.fire();
  }

  getTreeItem(element: ShellNode): vscode.TreeItem {
    if (element.kind === "section") {
      const item = new vscode.TreeItem(
        element.label,
        vscode.TreeItemCollapsibleState.Expanded,
      );
      item.contextValue = `multica.section.${this.section}`;
      return item;
    }
    const collapsible = vscode.TreeItemCollapsibleState.None;
    const item = new vscode.TreeItem(element.label, collapsible);
    if (element.kind === "issue" && element.description !== undefined) {
      item.description = element.description;
    }
    item.command = {
      command: "multica.openRoute",
      title: "Open",
      arguments: [element.route],
    };
    if (element.kind === "link") {
      item.iconPath = new vscode.ThemeIcon(element.icon ?? "link");
      item.contextValue = "multica.link";
    } else {
      item.iconPath = new vscode.ThemeIcon(
        element.read === false ? "mail" : "circle-outline",
      );
      item.contextValue = "multica.issue";
      item.resourceUri = vscode.Uri.parse(
        `multica:issue/${panelKey(element.route)}`,
      );
    }
    return item;
  }

  getChildren(element?: ShellNode): ShellNode[] {
    if (element === undefined) return this.roots;
    return [];
  }
}
