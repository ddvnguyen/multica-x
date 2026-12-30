import type { DshExternalWriterClaim, DshExternalWriterClaimResult, DshExternalWriterDelegate } from "./dsh.js";
import type { MulticaProxySettings } from "./proxy.js";

const TASK_SUPPLEMENT_CAPABILITY = "task-supplement-v1";

/** How long a readable workspace-slug list is reused before re-fetching. */
const DEFAULT_WORKSPACE_CACHE_TTL_MS = 60_000;

interface SnapshotTask {
  id: string;
  issue_id: string;
  status: string;
  session_id?: string | null;
  supplement_capability?: string | null;
  can_supplement?: boolean;
}

interface FoundTask {
  task: SnapshotTask;
  slug: string;
}

export interface ExternalWriterOptions {
  /** Readable workspace list cache lifetime; defaults to 60s. */
  workspaceCacheTtlMs?: number;
  /** Clock, for tests. */
  now?: () => number;
}

function buildHeaders(
  token: string,
  workspaceSlug: string,
  json = false,
): Record<string, string> {
  const headers: Record<string, string> = {
    Authorization: `Bearer ${token}`,
  };
  if (workspaceSlug !== "") {
    headers["X-Workspace-Slug"] = workspaceSlug;
  }
  if (json) {
    headers["Content-Type"] = "application/json";
  }
  return headers;
}

function findUniqueSteerableTask(tasks: readonly SnapshotTask[], sessionId: string): SnapshotTask | null {
  let match: SnapshotTask | null = null;
  for (const task of tasks) {
    if (
      task.status !== "running" ||
      task.supplement_capability !== TASK_SUPPLEMENT_CAPABILITY ||
      task.can_supplement !== true
    ) {
      continue;
    }
    if ((task.session_id?.trim() ?? "") !== sessionId) continue;
    if (match !== null) return null;
    match = task;
  }
  return match;
}

async function readErrorReason(res: Response): Promise<string> {
  try {
    const body = (await res.json()) as { error?: unknown; message?: unknown };
    if (typeof body.error === "string" && body.error.trim() !== "") return body.error.trim();
    if (typeof body.message === "string" && body.message.trim() !== "") return body.message.trim();
  } catch {
    // Non-JSON error body; fall back to HTTP status.
  }
  return `Multica supplement request failed (HTTP ${res.status})`;
}

/**
 * Create the host-side `externalWriters` delegate (M-911).
 *
 * When dsh refuses a prompt with `session/writer-held`, this delegate checks
 * whether a single running MMX task owns that session and forwards the prompt
 * to `POST /api/issues/:issueId/tasks/:taskId/supplements` with `mode` and
 * `client_request_id`. Anything else returns `unclaimed` so dsh keeps its
 * default `session/writer-held` behavior.
 */
export function createExternalWriterDelegate(
  settings: MulticaProxySettings,
  fetchFn: typeof fetch = fetch,
  options: ExternalWriterOptions = {},
): DshExternalWriterDelegate {
  const baseUrl = settings.serverUrl.replace(/\/+$/, "");
  const configuredSlug = settings.workspaceSlug.trim();
  const cacheTtlMs = options.workspaceCacheTtlMs ?? DEFAULT_WORKSPACE_CACHE_TTL_MS;
  const now = options.now ?? Date.now;
  let workspaceSlugs: { values: string[]; fetchedAt: number } | null = null;

  const findTaskInSlug = async (sessionId: string, slug: string): Promise<FoundTask | null> => {
    const snapshotRes = await fetchFn(`${baseUrl}/api/agent-task-snapshot`, {
      method: "GET",
      headers: buildHeaders(settings.token, slug),
    });
    if (!snapshotRes.ok) return null;
    const tasks = (await snapshotRes.json()) as SnapshotTask[];
    const task = findUniqueSteerableTask(Array.isArray(tasks) ? tasks : [], sessionId);
    return task === null ? null : { task, slug };
  };

  /** Readable workspace slugs, cached briefly so a probe burst costs one list. */
  const listWorkspaceSlugs = async (): Promise<string[]> => {
    const at = now();
    if (workspaceSlugs !== null && at - workspaceSlugs.fetchedAt < cacheTtlMs) {
      return workspaceSlugs.values;
    }
    const listRes = await fetchFn(`${baseUrl}/api/workspaces`, {
      method: "GET",
      headers: buildHeaders(settings.token, ""),
    });
    if (!listRes.ok) return [];
    let body: unknown;
    try {
      body = await listRes.json();
    } catch {
      return [];
    }
    const values = (Array.isArray(body) ? body : [])
      .map((row: unknown) => {
        if (row === null || typeof row !== "object") return "";
        const slug = (row as { slug?: unknown }).slug;
        return typeof slug === "string" ? slug.trim() : "";
      })
      .filter((slug) => slug !== "");
    workspaceSlugs = { values, fetchedAt: at };
    return values;
  };

  /**
   * Find the unique steerable task owning `sessionId`: try the configured slug
   * first, then probe every readable workspace when it is empty or unmatched.
   */
  const findTask = async (sessionId: string): Promise<FoundTask | null> => {
    if (configuredSlug !== "") {
      const found = await findTaskInSlug(sessionId, configuredSlug);
      if (found !== null) return found;
    }
    const slugs = (await listWorkspaceSlugs()).filter((slug) => slug !== configuredSlug);
    const matches: FoundTask[] = [];
    for (const slug of slugs) {
      const found = await findTaskInSlug(sessionId, slug);
      if (found !== null) matches.push(found);
    }
    return matches.length === 1 ? (matches[0] ?? null) : null;
  };

  return async (claim: DshExternalWriterClaim): Promise<DshExternalWriterClaimResult> => {
    const sessionId = claim.sessionId.trim();
    if (sessionId === "") return { status: "unclaimed" };

    const found = await findTask(sessionId);
    if (found === null) return { status: "unclaimed" };
    const { task, slug } = found;

    const content = claim.content.map((part) => part.text).join("\n");
    if (content.trim() === "") {
      return { status: "rejected", reason: "Prompt is empty" };
    }

    const supplementRes = await fetchFn(
      `${baseUrl}/api/issues/${encodeURIComponent(task.issue_id)}/tasks/${encodeURIComponent(task.id)}/supplements`,
      {
        method: "POST",
        headers: buildHeaders(settings.token, slug, true),
        body: JSON.stringify({
          content,
          mode: claim.mode,
          client_request_id: claim.requestId,
        }),
      },
    );
    if (supplementRes.ok) return { status: "accepted" };
    return { status: "rejected", reason: await readErrorReason(supplementRes) };
  };
}
