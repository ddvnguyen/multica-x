import type { DshExternalWriterClaim, DshExternalWriterClaimResult, DshExternalWriterDelegate } from "./dsh.js";
import type { MulticaProxySettings } from "./proxy.js";

const TASK_SUPPLEMENT_CAPABILITY = "task-supplement-v1";

interface SnapshotTask {
  id: string;
  issue_id: string;
  status: string;
  session_id?: string | null;
  supplement_capability?: string | null;
  can_supplement?: boolean;
}

function buildHeaders(settings: MulticaProxySettings, json = false): Record<string, string> {
  const headers: Record<string, string> = {
    Authorization: `Bearer ${settings.token}`,
  };
  if (settings.workspaceSlug !== "") {
    headers["X-Workspace-Slug"] = settings.workspaceSlug;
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
): DshExternalWriterDelegate {
  const baseUrl = settings.serverUrl.replace(/\/+$/, "");

  return async (claim: DshExternalWriterClaim): Promise<DshExternalWriterClaimResult> => {
    const sessionId = claim.sessionId.trim();
    if (sessionId === "") return { status: "unclaimed" };

    const snapshotRes = await fetchFn(`${baseUrl}/api/agent-task-snapshot`, {
      method: "GET",
      headers: buildHeaders(settings),
    });
    if (!snapshotRes.ok) return { status: "unclaimed" };

    const tasks = (await snapshotRes.json()) as SnapshotTask[];
    const task = findUniqueSteerableTask(Array.isArray(tasks) ? tasks : [], sessionId);
    if (task === null) return { status: "unclaimed" };

    const content = claim.content.map((part) => part.text).join("\n");
    if (content.trim() === "") {
      return { status: "rejected", reason: "Prompt is empty" };
    }

    const supplementRes = await fetchFn(
      `${baseUrl}/api/issues/${encodeURIComponent(task.issue_id)}/tasks/${encodeURIComponent(task.id)}/supplements`,
      {
        method: "POST",
        headers: buildHeaders(settings, true),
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
