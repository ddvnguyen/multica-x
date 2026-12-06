import * as vscode from "vscode";
import { serverUrl, workspaceSlug, readToken } from "./config";

/**
 * The host's own Multica client for the native shell.
 *
 * The panels talk to Multica through the relay (fetch + sockets bridged from
 * each webview); the side bar, badges, status bar and quick picks are plain host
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
  archived: boolean;
  created_at: string;
  snoozed_until?: string | null;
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
  id: string;
}

const AUTH_COOKIE = "multica_auth";

export class MulticaApiError extends Error {
  readonly httpStatus?: number;
  constructor(message: string, httpStatus?: number) {
    super(message);
    this.httpStatus = httpStatus;
  }
}

async function context(
  extensionContext: vscode.ExtensionContext,
): Promise<Context> {
  const base = serverUrl().replace(/\/+$/, "");
  if (base === "") {
    throw new MulticaApiError("Set multica.serverUrl first.");
  }
  const token = await readToken(extensionContext);
  if (token === null) {
    throw new MulticaApiError("Multica is not signed in.");
  }
  // One identity for every call: the workspace id the server routes on (the
  // `{id}` the handlers parse as a UUID). The configured slug wins; else the
  // first workspace the token can read. The id also rides the header the
  // other endpoints route on, so one failed list never reads as signed out.
  const { id, slug } = await resolveWorkspace(extensionContext, base, token);
  const headers: Record<string, string> = {
    authorization: `Bearer ${token}`,
    cookie: `${AUTH_COOKIE}=${token}`,
    accept: "application/json",
    "X-Workspace-Slug": slug,
  };
  return { base, headers, slug, id };
}

async function resolveWorkspace(
  extensionContext: vscode.ExtensionContext,
  base: string,
  token: string,
): Promise<{ id: string; slug: string }> {
  const configured = workspaceSlug().trim();
  const workspaces = await authedGet<HostWorkspace[]>(
    base,
    token,
    "/api/workspaces",
  );
  void extensionContext;
  if (configured !== "") {
    const match = workspaces.find((workspace) => workspace.slug === configured);
    if (match === undefined) {
      throw new MulticaApiError(`Workspace "${configured}" is not visible to this token.`);
    }
    return { id: match.id, slug: match.slug };
  }
  const first = workspaces[0];
  if (first === undefined) {
    throw new MulticaApiError("This token can read no workspace.");
  }
  return { id: first.id, slug: first.slug };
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
    throw new MulticaApiError(
      `Multica responded ${response.status} to ${path}`,
      response.status,
    );
  }
  return (await response.json()) as T;
}



async function authedGet<T>(
  base: string,
  token: string,
  path: string,
): Promise<T> {
  const response = await fetch(`${base}${path}`, {
    headers: {
      authorization: `Bearer ${token}`,
      cookie: `${AUTH_COOKIE}=${token}`,
      accept: "application/json",
    },
    redirect: "manual",
  });
  if (!response.ok) {
    throw new MulticaApiError(
      `Multica responded ${response.status} to ${path}`,
      response.status,
    );
  }
  return (await response.json()) as T;
}

async function authedContext(
  extensionContext: vscode.ExtensionContext,
): Promise<{ base: string; token: string }> {
  const base = serverUrl().replace(/\/+$/, "");
  if (base === "") {
    throw new MulticaApiError("Set multica.serverUrl first.");
  }
  const token = await readToken(extensionContext);
  if (token === null) {
    throw new MulticaApiError("Multica is not signed in.");
  }
  return { base, token };
}

export async function listWorkspaces(
  extensionContext: vscode.ExtensionContext,
): Promise<HostWorkspace[]> {
  const { base, token } = await authedContext(extensionContext);
  return authedGet<HostWorkspace[]>(base, token, "/api/workspaces");
}

export async function listMyIssues(
  extensionContext: vscode.ExtensionContext,
): Promise<HostIssueSummary[]> {
  const me = await get<{ id: string }>(extensionContext, "/api/me");
  // All non-done work, no limit: a capped window fills with one status
  // (in_review) and hides the rest of the queue.
  const params = new URLSearchParams({
    involves_user_id: me.id,
    open_only: "true",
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
  // The `{id}` segment is a UUID the server parses (askplan.go); a slug
  // answers 400 and would blank the whole shell snapshot.
  const { id } = await context(extensionContext);
  const params = new URLSearchParams({ state, limit: "50" });
  return get<{
    items: HostDecisionItem[];
    pending_count: number;
  }>(
    extensionContext,
    `/api/workspaces/${encodeURIComponent(id)}/decisions?${params}`,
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


/**
 * One row of an issue's execution history: only the fields Open worktree
 * needs. The list endpoint returns the newest runs first.
 */
export interface HostIssueRun {
  id: string;
  status: string;
  work_dir?: string;
  durable_work_dir?: string;
  branch_name?: string;
}

export async function listIssueRuns(
  extensionContext: vscode.ExtensionContext,
  issueId: string,
): Promise<HostIssueRun[]> {
  return get<HostIssueRun[]>(
    extensionContext,
    `/api/issues/${encodeURIComponent(issueId)}/task-runs`,
  );
}

/** The issue body text, for seeding "new issue from a selection". */
export async function getIssueDescription(
  extensionContext: vscode.ExtensionContext,
  id: string,
): Promise<string> {
  const issue = await get<{ description?: string | null }>(
    extensionContext,
    `/api/issues/${encodeURIComponent(id)}`,
  );
  return issue.description ?? "";
}
export async function getUnreadCount(
  extensionContext: vscode.ExtensionContext,
): Promise<number> {
  // Server-computed, same newest-per-issue rule as the list the badge
  // describes: deriving it from listInbox() would count raw rows.
  const { id } = await context(extensionContext);
  const rows = await get<Array<{ workspace_id: string; count: number }>>(
    extensionContext,
    "/api/inbox/unread-summary",
  );
  return (
    rows.find((row) => row.workspace_id === id)?.count ??
    rows.reduce(
      (total, row) => total + (Number.isFinite(row.count) ? row.count : 0),
      0,
    )
  );
}

export async function createIssue(
  extensionContext: vscode.ExtensionContext,
  title: string,
  description?: string,
): Promise<HostIssueSummary> {
  const { base, headers } = await context(extensionContext);
  const { slug } = await context(extensionContext);
  if (slug !== "") headers["X-Workspace-Slug"] = slug;
  const response = await fetch(`${base}/api/issues`, {
    method: "POST",
    headers: { ...headers, "content-type": "application/json" },
    body: JSON.stringify(description === undefined ? { title } : { title, description }),
    redirect: "manual",
  });
  if (!response.ok) {
    throw new MulticaApiError(
      "Multica responded with an error to POST /api/issues",
      response.status,
    );
  }
  return (await response.json()) as HostIssueSummary;
}
