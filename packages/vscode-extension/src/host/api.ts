import * as vscode from "vscode";
import { serverUrl, workspaceSlug, readToken } from "./config";

/**
 * The host's own Multica client for the native shell.
 *
 * The panels talk to Multica through the relay (fetch + sockets bridged from
 * each webview); the trees, badges, status bar and quick picks are plain host
 * code and need plain REST. One thin client keeps that honest: same auth
 * (SecretStorage token, then `MULTICA_VSCODE_TOKEN`), same `X-Workspace-Slug`
 * header, and the workspace id resolved once per call from the slug the
 * panels themselves use. Anything richer (caching, realtime) lives in the
 * panels; the host shows a snapshot and refreshes on events.
 */

export interface HostIssueSummary {
  id: string;
  identifier: string;
  title: string;
  status: string;
  assignee_type?: string | null;
  assignee_id?: string | null;
}

export interface HostInboxItem {
  id: string;
  title: string;
  read: boolean;
  issue_id: string | null;
  issue_identifier?: string | null;
}

export interface HostDecisionItem {
  kind: string;
  source_id: string;
  issue_id: string;
  issue_title: string;
  status: string;
}

export interface HostWorkspace {
  id: string;
  slug: string;
  name: string;
}

interface Context {
  base: string;
  headers: Record<string, string>;
  slug: string;
}

const AUTH_COOKIE = "multica_auth";

async function context(
  extensionContext: vscode.ExtensionContext,
): Promise<Context> {
  const base = serverUrl().replace(/\/+$/, "");
  if (base === "") throw new Error("Set multica.serverUrl first.");
  const token = await readToken(extensionContext);
  if (token === null) throw new Error("Multica is not signed in.");
  const slug = workspaceSlug();
  const headers: Record<string, string> = {
    authorization: `Bearer ${token}`,
    cookie: `${AUTH_COOKIE}=${token}`,
    accept: "application/json",
  };
  if (slug !== "") headers["X-Workspace-Slug"] = slug;
  return { base, headers, slug };
}

async function get<T>(
  extensionContext: vscode.ExtensionContext,
  path: string,
): Promise<T> {
  const { base, headers } = await context(extensionContext);
  const response = await fetch(`${base}${path}`, {
    headers,
    redirect: "manual",
  });
  if (!response.ok) {
    throw new Error(`Multica responded ${response.status} to ${path}`);
  }
  return (await response.json()) as T;
}

async function resolveWorkspaceId(
  extensionContext: vscode.ExtensionContext,
): Promise<string> {
  const { slug } = await context(extensionContext);
  const workspaces = await get<HostWorkspace[]>(
    extensionContext,
    "/api/workspaces",
  );
  if (slug !== "") {
    const match = workspaces.find((entry) => entry.slug === slug);
    if (match === undefined) {
      throw new Error(`Workspace "${slug}" is not readable with this token.`);
    }
    return match.id;
  }
  const first = workspaces[0];
  if (first === undefined) throw new Error("This token can read no workspace.");
  return first.id;
}

export async function listWorkspaces(
  extensionContext: vscode.ExtensionContext,
): Promise<HostWorkspace[]> {
  return get<HostWorkspace[]>(extensionContext, "/api/workspaces");
}

export async function listMyIssues(
  extensionContext: vscode.ExtensionContext,
): Promise<HostIssueSummary[]> {
  const me = await get<{ id: string }>(extensionContext, "/api/me");
  const params = new URLSearchParams({
    involves_user_id: me.id,
    limit: "100",
  });
  const response = await get<{ issues: HostIssueSummary[] }>(
    extensionContext,
    `/api/issues?${params}`,
  );
  return response.issues ?? [];
}

export async function listInbox(
  extensionContext: vscode.ExtensionContext,
): Promise<HostInboxItem[]> {
  return get<HostInboxItem[]>(extensionContext, "/api/inbox");
}

export async function listDecisions(
  extensionContext: vscode.ExtensionContext,
  state: "pending" | "answered" = "pending",
): Promise<{ items: HostDecisionItem[]; pending_count: number }> {
  const workspaceId = await resolveWorkspaceId(extensionContext);
  const params = new URLSearchParams({ state, limit: "50" });
  return get<{
    items: HostDecisionItem[];
    pending_count: number;
  }>(
    extensionContext,
    `/api/workspaces/${encodeURIComponent(workspaceId)}/decisions?${params}`,
  );
}

export async function searchIssues(
  extensionContext: vscode.ExtensionContext,
  query: string,
): Promise<HostIssueSummary[]> {
  const trimmed = query.trim();
  if (trimmed === "") return [];
  const params = new URLSearchParams({ q: trimmed, limit: "20" });
  const response = await get<{ issues: HostIssueSummary[] }>(
    extensionContext,
    `/api/issues/search?${params}`,
  );
  return response.issues ?? [];
}

export async function getIssue(
  extensionContext: vscode.ExtensionContext,
  id: string,
): Promise<HostIssueSummary> {
  return get<HostIssueSummary>(
    extensionContext,
    `/api/issues/${encodeURIComponent(id)}`,
  );
}

export async function getUnreadCount(
  extensionContext: vscode.ExtensionContext,
): Promise<number> {
  const rows = await get<Array<{ workspace_id: string; count: number }>>(
    extensionContext,
    "/api/inbox/unread-summary",
  );
  return rows.reduce(
    (total, row) => total + (Number.isFinite(row.count) ? row.count : 0),
    0,
  );
}

export async function createIssue(
  extensionContext: vscode.ExtensionContext,
  title: string,
): Promise<HostIssueSummary> {
  const { base, headers } = await context(extensionContext);
  const { slug } = await context(extensionContext);
  if (slug !== "") headers["X-Workspace-Slug"] = slug;
  const response = await fetch(`${base}/api/issues`, {
    method: "POST",
    headers: { ...headers, "content-type": "application/json" },
    body: JSON.stringify({ title }),
    redirect: "manual",
  });
  if (!response.ok) {
    throw new Error(`Multica responded ${response.status} to POST /api/issues`);
  }
  return (await response.json()) as HostIssueSummary;
}
