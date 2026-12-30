import type { AgentTask } from "../fork";

/**
 * Which running MMX turn owns each dsh session, outside React.
 *
 * The composer takeover in the dsh chat has to answer one question at render
 * time — "is this session driven by a Multica run I may steer?" — and it has to
 * answer it from the shell's React 18 tree, where none of this package's hooks
 * can run (see `seat.ts`). So the answer lives here: the island's reporter
 * writes it, `selectOwnedSession` reads it, and the takeover component repaints
 * itself when it changes.
 *
 * Ownership is keyed on `session_id`, the session the run actually writes to.
 * `prior_session_id` is wrong for this: a seeded run may abandon the session it
 * resumed from and continue in a fresh one, so a match on the prior id can miss
 * the live turn or collide with the session that replaced it.
 *
 * A session is taken over only when exactly one *running* task claims it, and
 * only when that task negotiated `task-supplement-v1` and the server says this
 * viewer may supplement it. Anything else — no match, two matches, no
 * capability — declines, and the shell's own composer stays in place.
 *
 * Ownership is scoped by workspace: each workspace's snapshot replaces only
 * that workspace's map, so switching `moct` → `hydrainfer` never moves `moct`'s
 * live running sessions into `ended`. The selectors read only the active
 * workspace's scope: a session owned by another workspace is not the current
 * panel's turn, so the chip disappears on switch instead of showing a stale
 * "running" state, and a click can only open an issue in the workspace whose
 * snapshot supplied the owner.
 */

/** The server-negotiated capability a steerable turn must carry. */
export const TASK_SUPPLEMENT_CAPABILITY = "task-supplement-v1";

/** One running MMX turn, reduced to what the takeover needs. */
export interface OwnedSession {
  /** Exact turn a message is bound to; never resolved by agent or issue. */
  taskId: string;
  /** The issue the run belongs to; the supplement route is issue-scoped. */
  issueId: string;
  /** Human-readable issue key (e.g. `M-846`) when supplied by the snapshot. */
  issueIdentifier?: string;
  /** Agent that owns the run, for the takeover's header line. */
  agentId: string;
}

/** Indicator state for a dsh session owned by an MMX task. */
export interface SessionIndicator {
  readonly owner: OwnedSession;
  readonly status: "running" | "ended";
}

/** One message this composer queued, with the state the server last reported. */
export interface QueuedSupplement {
  /** The comment the supplement created; the queued row is keyed by it. */
  commentId: string;
  /** Task the message was bound to. */
  taskId: string;
  /** What the reader typed, kept so the row can show it. */
  content: string;
  /** The delivery mode the message was sent with. */
  mode: "steer" | "queue";
  /** Server receipt state: `pending`, `delivered`, `failed`, `steered`. */
  status: string;
}

interface WorkspaceOwnership {
  owned: Map<string, OwnedSession>;
  ended: Map<string, OwnedSession>;
}

/** One ownership scope per workspace; sessions are globally unique per run. */
let scopes = new Map<string, WorkspaceOwnership>();
/** Workspace scope the shell selectors currently answer from. */
let activeWorkspace = "";
const listeners = new Set<() => void>();
const queued = new Map<string, QueuedSupplement[]>();

function emptyOwnership(): WorkspaceOwnership {
  return { owned: new Map(), ended: new Map() };
}

/** True when the task is a live turn this viewer may add a message to. */
export function isSteerableTask(task: AgentTask): boolean {
  return (
    task.status === "running" &&
    task.supplement_capability === TASK_SUPPLEMENT_CAPABILITY &&
    task.can_supplement === true
  );
}

/**
 * Replace one workspace's ownership map from its snapshot.
 *
 * Duplicate claims are dropped rather than resolved: two running tasks pinned
 * to one session is not a case this composer can serve correctly (a message
 * could steer the wrong turn), so both decline and the shell keeps its own
 * composer. The server has no structural guard against it — dsh resumes a
 * session, so the same id can legitimately belong to two sequential runs, and
 * only the running ones are considered here.
 *
 * Only this workspace's scope is reconciled: another workspace's live sessions
 * keep their state until that workspace's own snapshot says otherwise.
 */
export function setActiveWorkspace(workspaceId: string): void {
  const key = workspaceId.trim();
  if (key === activeWorkspace) return;
  activeWorkspace = key;
  notify();
}

export function setAgentTasks(
  tasks: readonly AgentTask[] | null | undefined,
  workspaceId = "",
): void {
  const key = workspaceId.trim();
  const switched = key !== activeWorkspace;
  activeWorkspace = key;
  const previous = scopes.get(key) ?? emptyOwnership();
  const next = new Map<string, OwnedSession>();
  const clashes = new Set<string>();
  for (const task of tasks ?? []) {
    if (!isSteerableTask(task)) continue;
    const sessionId = task.session_id?.trim() ?? "";
    if (sessionId === "") continue;
    if (next.has(sessionId)) {
      clashes.add(sessionId);
      continue;
    }
    const issueIdentifier = task.issue_identifier?.trim();
    next.set(sessionId, {
      taskId: task.id,
      issueId: task.issue_id,
      ...(issueIdentifier ? { issueIdentifier } : {}),
      agentId: task.agent_id,
    });
  }
  for (const sessionId of clashes) next.delete(sessionId);
  const nextEnded = new Map(previous.ended);
  for (const sessionId of clashes) nextEnded.delete(sessionId);
  for (const sessionId of next.keys()) nextEnded.delete(sessionId);
  for (const [sessionId, prev] of previous.owned) {
    if (!next.has(sessionId) && !clashes.has(sessionId)) {
      nextEnded.set(sessionId, prev);
    }
  }
  if (
    !switched &&
    sameOwners(previous.owned, next) &&
    sameOwners(previous.ended, nextEnded)
  ) {
    return;
  }
  if (!scopes.has(key) && next.size === 0 && nextEnded.size === 0) {
    // Nothing to record for a workspace this store has never seen; avoid
    // creating an empty scope for a blank snapshot. A switch still repaints.
    if (switched) notify();
    return;
  }
  scopes.set(key, { owned: next, ended: nextEnded });
  notify();
}

function activeScopes(): WorkspaceOwnership[] {
  if (activeWorkspace !== "") {
    const only = scopes.get(activeWorkspace);
    return only === undefined ? [] : [only];
  }
  return [...scopes.values()];
}

/** The turn that owns one session, or null when this composer must decline. */
export function selectOwnedSession(sessionId: string | undefined | null): OwnedSession | null {
  if (sessionId === undefined || sessionId === null) return null;
  for (const scope of activeScopes()) {
    const live = scope.owned.get(sessionId);
    if (live !== undefined) return live;
  }
  return null;
}

/** The MMX task indicator for a dsh session (running or recently ended), or null. */
export function selectSessionIndicator(sessionId: string | undefined | null): SessionIndicator | null {
  if (sessionId === undefined || sessionId === null) return null;
  for (const scope of activeScopes()) {
    const live = scope.owned.get(sessionId);
    if (live !== undefined) return { owner: live, status: "running" };
  }
  for (const scope of activeScopes()) {
    const past = scope.ended.get(sessionId);
    if (past !== undefined) return { owner: past, status: "ended" };
  }
  return null;
}

/** Observe ownership and queue changes; the returned function unsubscribes. */
export function subscribe(listener: () => void): () => void {
  listeners.add(listener);
  return () => {
    listeners.delete(listener);
  };
}

/** Every message this composer queued for one task, oldest first. */
export function queuedFor(taskId: string): readonly QueuedSupplement[] {
  return queued.get(taskId) ?? [];
}

/** Record a message the server accepted for a later turn. */
export function addQueued(item: QueuedSupplement): void {
  const rows = queued.get(item.taskId) ?? [];
  if (rows.some((row) => row.commentId === item.commentId)) return;
  queued.set(item.taskId, [...rows, item]);
  notify();
}

/** Drop one queued row, e.g. after the turn ended without delivering it. */
export function removeQueued(taskId: string, commentId: string): void {
  const rows = queued.get(taskId);
  if (rows === undefined) return;
  const next = rows.filter((row) => row.commentId !== commentId);
  if (next.length === rows.length) return;
  queued.set(taskId, next);
  notify();
}

/** Clear everything. Tests only: a page reload is what ends a real store. */
export function resetSteerStore(): void {
  scopes = new Map();
  activeWorkspace = "";
  queued.clear();
  notify();
}

function notify(): void {
  for (const listener of [...listeners]) listener();
}

function sameOwners(a: Map<string, OwnedSession>, b: Map<string, OwnedSession>): boolean {
  if (a.size !== b.size) return false;
  for (const [key, value] of a) {
    const other = b.get(key);
    if (other === undefined) return false;
    if (other.taskId !== value.taskId) return false;
    if (other.issueId !== value.issueId) return false;
    if (other.issueIdentifier !== value.issueIdentifier) return false;
    if (other.agentId !== value.agentId) return false;
  }
  return true;
}
