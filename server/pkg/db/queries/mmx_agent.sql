-- Fork-only agent & task queue queries extracted from agent.sql (Tier 3 seam).
-- Keeping these in a fork-owned file shrinks the diff against upstream agent.sql
-- and its generated agent.sql.go while preserving identical sqlc Go signatures.

-- name: SetAgentTaskQueueAccount :one
-- agent_task_queue has no updated_at column; touch only the lease marker.
UPDATE agent_task_queue SET account_id = $2
WHERE id = $1
RETURNING *;

-- name: SetAgentAccount :one
-- Sets the agent's account selection. Mode and id are written together so the
-- agent_account_mode_consistent CHECK can never see a half-applied change.
UPDATE agent SET account_mode = $2, account_id = sqlc.narg('account_id'), updated_at = now()
WHERE id = $1
RETURNING *;

-- name: ClearAgentRole :one
-- M-423: explicit NULL-clear for agent.role (COALESCE-based UpdateAgent
-- cannot restore NULL). The API layer routes "role cleared → legacy
-- unfiltered" through this dedicated query.
UPDATE agent SET role = NULL, updated_at = now()
WHERE id = $1
RETURNING *;

-- name: ClearAgentImplementsRole :one
-- M-501: explicit NULL-clear for implements_role_id. The COALESCE-based
-- UpdateAgent cannot restore NULL, so removing an Agent's Role link routes
-- through this dedicated query.
UPDATE agent SET implements_role_id = NULL, updated_at = now()
WHERE id = $1
RETURNING *;

-- name: ClearAgentTierRole :one
-- M-501: explicit NULL-clear for a Role's tier_role selection.
UPDATE agent SET tier_role = NULL, updated_at = now()
WHERE id = $1
RETURNING *;

-- name: RoleHasOptedInImplementer :one
-- M-752 R5: whether the Role is implemented by an agent that opted in to
-- trusted automation. An implementing agent inherits the Role's instructions
-- and enabled skills (service/role_composition.go), so changing the Role
-- changes what that trusted agent is told to do. The link only protects this
-- way: an Agent's own content never reaches the Role. Archived implementers
-- count — they hold the link and can be restored — and the workspace check
-- mirrors the composition, which refuses a Role from another workspace.
SELECT EXISTS (
    SELECT 1
    FROM agent implementer
    WHERE implementer.implements_role_id = sqlc.arg('role_id')
      AND implementer.workspace_id = sqlc.arg('workspace_id')
      AND implementer.subtype = 'agent'
      AND (implementer.allow_human_triggered_admin OR implementer.allow_cross_workspace)
) AS protected;

-- name: ListAgentsImplementingRole :many
-- M-567: the dependents that must be unlinked before a Role can be converted
-- back into a plain Agent. Archived rows are excluded — they hold no live
-- link the user needs to undo — and the converting row excludes itself.
SELECT id, name FROM agent
WHERE implements_role_id = @role_id
  AND id <> sqlc.arg('exclude_agent_id')
  AND archived_at IS NULL
ORDER BY name;

-- name: CountActiveTasksForAgent :one
-- M-567: a subtype conversion would change the composition and runtime
-- routing of work already in flight, so it is refused while any non-terminal
-- task exists. Keeps the same status set as the cancel/termination queries.
SELECT count(*) FROM agent_task_queue
WHERE agent_id = $1
  AND status IN ('queued', 'deferred', 'dispatched', 'running', 'waiting_local_directory', 'blocked');

-- name: ListLatestRunStampsForIssues :many
-- Deterministic bound-identity stamp per issue for the issue list / board /
-- inbox / detail surfaces (M-907, M-999): the tier comes from the sticky
-- (issue, assignee Role) binding when one exists, else from the assigned
-- Role's own latest visible run — never from another agent's run on the same
-- issue. Issues without an agent assignee fall back to their latest visible
-- run. One row per issue; issues with neither a binding nor a visible run are
-- absent (no tier, no model). Visibility mirrors handler.visibleTaskHistory:
-- an unused fallback created for a run that never started must not stamp the
-- issue.
SELECT DISTINCT ON (i.id)
    i.id AS issue_id,
    COALESCE(b.tier_id, task.tier_id)::uuid AS tier_id,
    CASE WHEN b.tier_id IS NOT NULL THEN b.bound_by = 'explicit' ELSE COALESCE(task.tier_explicit, false) END::boolean AS tier_explicit,
    COALESCE(task.tier_parked, false)::boolean AS tier_parked,
    task.model_override,
    task.runtime_id,
    task.context
FROM issue i
LEFT JOIN issue_role_tier_binding b
  ON b.issue_id = i.id
 AND i.assignee_type = 'agent'
 AND i.assignee_id IS NOT NULL
 AND b.agent_id = i.assignee_id
LEFT JOIN agent_task_queue task
  ON task.issue_id = i.id
 AND NOT (task.escalation_for_task_id IS NOT NULL AND task.started_at IS NULL
          AND task.status IN ('deferred', 'cancelled'))
 AND (
      i.assignee_type IS DISTINCT FROM 'agent'
      OR i.assignee_id IS NULL
      OR (task.agent_id = i.assignee_id AND (b.tier_id IS NULL OR task.tier_id = b.tier_id))
     )
WHERE i.id = ANY(sqlc.arg('issue_ids')::uuid[])
ORDER BY i.id,
         (task.agent_id IS NOT DISTINCT FROM i.assignee_id) DESC,
         task.created_at DESC, task.id DESC;

-- name: SetTaskTurnEndRouterContext :exec
-- Persist the reason for a derived turn-end run on its task so routing can
-- dedupe recent runs and report productivity without another table.
UPDATE agent_task_queue
SET context = COALESCE(context, '{}'::jsonb) || jsonb_build_object(
    'turn_end_router', jsonb_build_object(
        'origin', 'derived',
        'reason', sqlc.arg('reason')::text,
        'destination', sqlc.arg('destination')::text,
        'state_hash', sqlc.arg('state_hash')::text,
        'baseline_status', sqlc.arg('baseline_status')::text,
        'baseline_comment_count', sqlc.arg('baseline_comment_count')::bigint,
        'baseline_head_sha', sqlc.arg('baseline_head_sha')::text
    )
)
WHERE id = sqlc.arg('id');

-- name: HasTurnEndRouterStateHash :one
-- Dedupe a repeated role handoff for the same state, while allowing escalation
-- from a continuation to the Orchestrator and then to the Leader on that state.
SELECT EXISTS (
    SELECT 1 FROM agent_task_queue
    WHERE issue_id = sqlc.arg('issue_id')
      AND context -> 'turn_end_router' ->> 'origin' = 'derived'
      AND context -> 'turn_end_router' ->> 'state_hash' = sqlc.arg('state_hash')::text
      AND context -> 'turn_end_router' ->> 'destination' = sqlc.arg('destination')::text
) AS exists;

-- name: HasTurnEndRouterReviewForHead :one
SELECT EXISTS (
    SELECT 1 FROM agent_task_queue
    WHERE issue_id = sqlc.arg('issue_id')
      AND context -> 'turn_end_router' ->> 'origin' = 'derived'
      AND context -> 'turn_end_router' ->> 'destination' = 'architect'
      AND context -> 'turn_end_router' ->> 'baseline_head_sha' = sqlc.arg('head_sha')::text
) AS exists;

-- name: HasTurnEndRouterPRWakeup :one
SELECT EXISTS (
    SELECT 1 FROM issue_wakeup
    WHERE issue_id = sqlc.arg('issue_id') AND agent_id = sqlc.arg('agent_id')
      AND enabled AND disabled_at IS NULL
      AND condition ->> 'type' = 'pull_request'
      AND condition ->> 'event' = 'checks_finished'
) AS exists;

-- name: SetTaskTurnEndRouterProductive :exec
UPDATE agent_task_queue
SET context = jsonb_set(
    COALESCE(context, '{}'::jsonb),
    '{turn_end_router,productive}',
    to_jsonb(sqlc.arg('productive')::boolean),
    true
)
WHERE id = sqlc.arg('id')
  AND context -> 'turn_end_router' ->> 'origin' = 'derived';

-- name: SetTaskFailoverSupersededBy :exec
-- Mark a failed auto-tier attempt as superseded by the replacement run the
-- tier failover enqueued (M-919). The issue timeline folds it out of its run
-- slot; Execution history still shows the attempt for audit.
UPDATE agent_task_queue
SET context = COALESCE(context, '{}'::jsonb) || jsonb_build_object(
    'failover_superseded_by_task_id', sqlc.arg('superseded_by')::text
)
WHERE id = sqlc.arg('id');

-- name: CountRecentTurnEndRouterRuns :one
SELECT count(*)::bigint
FROM agent_task_queue
WHERE issue_id = sqlc.arg('issue_id')
  AND id <> sqlc.arg('source_task_id')
  AND context -> 'turn_end_router' ->> 'origin' = 'derived'
  AND created_at >= now() - interval '2 minutes';

-- name: CountTurnEndRouterRunsSince :one
SELECT count(*)::bigint AS run_count,
       count(*) FILTER (WHERE
           (context -> 'turn_end_router' ->> 'productive')::boolean = true
       )::bigint AS productive_count
FROM agent_task_queue
WHERE issue_id = sqlc.arg('issue_id')
  AND context -> 'turn_end_router' ->> 'origin' = 'derived'
  AND created_at >= now() - interval '24 hours';

-- name: ListTurnEndRouterReasonMetrics :many
SELECT COALESCE(context -> 'turn_end_router' ->> 'reason', '')::text AS reason,
       COALESCE(context -> 'turn_end_router' ->> 'destination', '')::text AS destination,
       count(*)::bigint AS run_count,
       count(*) FILTER (WHERE (context -> 'turn_end_router' ->> 'productive')::boolean = true)::bigint AS productive_count
FROM agent_task_queue task
JOIN issue i ON i.id = task.issue_id
WHERE i.workspace_id = sqlc.arg('workspace_id')
  AND context -> 'turn_end_router' ->> 'origin' = 'derived'
  AND task.created_at >= sqlc.arg('since')::timestamptz
GROUP BY reason, destination
ORDER BY reason, destination;

-- name: ListTurnEndRouterIssueRunHistogram :many
SELECT run_count::bigint AS runs_per_issue, count(*)::bigint AS issue_count
FROM (
    SELECT task.issue_id, count(*) AS run_count
    FROM agent_task_queue task
    JOIN issue i ON i.id = task.issue_id
    WHERE i.workspace_id = sqlc.arg('workspace_id')
      AND task.context -> 'turn_end_router' ->> 'origin' = 'derived'
      AND task.created_at >= sqlc.arg('since')::timestamptz
    GROUP BY task.issue_id
) per_issue
GROUP BY run_count
ORDER BY run_count;

-- name: CountTurnEndRouterShadowWouldQueueSince :one
SELECT count(*)::bigint
FROM activity_log
WHERE workspace_id = sqlc.arg('workspace_id')
  AND action = 'turn_end_router_shadow'
  AND created_at >= sqlc.arg('since')::timestamptz;

-- name: CountWorkspaceTurnEndRouterRunsSince :one
SELECT count(*)::bigint AS run_count,
       count(*) FILTER (WHERE (task.context -> 'turn_end_router' ->> 'productive')::boolean = true)::bigint AS productive_count
FROM agent_task_queue task
JOIN issue i ON i.id = task.issue_id
WHERE i.workspace_id = sqlc.arg('workspace_id')
  AND task.context -> 'turn_end_router' ->> 'origin' = 'derived'
  AND task.created_at >= now() - interval '24 hours';

-- name: CancelPendingTasksByIssueAndAgent :many
-- Cancels the not-yet-started tasks for a single (issue, agent) pair, so the
-- manual rerun flow can enqueue a replacement without colliding with
-- idx_one_pending_task_per_issue_agent_v2 and without dropping the rerun's own
-- attribution onto a row somebody else created.
--
-- 'running' and 'waiting_local_directory' are deliberately NOT cancelled: an
-- agent is executing in them. Neither status appears in that unique index, so a
-- fresh queued row can be inserted alongside one, and ClaimAgentTask's
-- per-(issue, agent) serialization holds the new row until the active run
-- reaches a terminal state. Cancelling them made a manual rerun kill the pass
-- the agent was still working on; interrupting an in-flight run is CancelTask's
-- job, not rerun's.
--
-- Everything that has NOT begun executing is still cleared, including deferred
-- escalations, so rerun keeps its prior "replace the pending plan" behaviour for
-- those rows.
--
-- S1-A1: 'blocked' IS cleared here (unlike running/waiting_local_directory):
-- a parked task holds no executing agent, and a manual rerun is the member
-- explicitly replacing the pending work — leaving the parked card would later
-- enqueue a second run from a stale answer. The service layer withdraws the
-- open card / cancels the open plan with the same transaction.
UPDATE agent_task_queue
SET status = 'cancelled', completed_at = now(), prepare_lease_expires_at = NULL,
    cancelled_by_type = 'system', cancelled_by_id = NULL, cancelled_by_name = NULL
WHERE issue_id = $1 AND agent_id = $2
  AND status IN ('queued', 'dispatched', 'deferred', 'blocked')
RETURNING *;

-- name: ListChatTasks :many
-- M-1067: this agent's task rows on one chat session, newest first. The chat
-- warm-affinity resolver needs the tier/member stamps of the conversation's
-- history (it is how it learns which tier the conversation is open on and
-- which session belongs to which route). Unfiltered like ListTasksByIssue
-- for the same reason: the chat scope is already the narrowing.
SELECT * FROM agent_task_queue
WHERE chat_session_id = $1 AND agent_id = $2
ORDER BY created_at DESC;

-- name: GetClaimFenceBlocker :one
-- M-769: answers "why was nothing claimed" for a claim that saw visible
-- candidates and still returned no row. The only fence that produces that
-- shape is S1-A1's per-(issue, agent) serialization, so this returns the oldest
-- queued task for the agent together with the active task that makes it
-- unclaimable — the same scope comparison ClaimAgentTask applies, kept in sync
-- by hand because SQL cannot share the predicate.
--
-- Read-only and polled by the daemon only on that already-rare no_tasks path,
-- so it adds no latency to a healthy claim. pgx.ErrNoRows means no fence is
-- blocking (another request may simply have won the row).
SELECT
    queued.id AS queued_task_id,
    queued.created_at AS queued_created_at,
    active.id AS active_task_id,
    active.status AS active_status,
    active.started_at AS active_started_at
FROM agent_task_queue queued
JOIN agent_task_queue active
  ON active.agent_id = queued.agent_id
 AND active.id <> queued.id
 AND active.status IN ('dispatched', 'running', 'waiting_local_directory')
 AND (
   (queued.issue_id IS NOT NULL AND active.issue_id = queued.issue_id)
   OR (queued.chat_session_id IS NOT NULL AND active.chat_session_id = queued.chat_session_id)
   OR (queued.doc_id IS NOT NULL AND active.doc_id = queued.doc_id)
   OR (
     queued.issue_id IS NULL
     AND queued.chat_session_id IS NULL
     AND queued.autopilot_run_id IS NULL
     AND queued.doc_id IS NULL
     AND active.issue_id IS NULL
     AND active.chat_session_id IS NULL
     AND active.autopilot_run_id IS NULL
     AND active.doc_id IS NULL
   )
 )
WHERE queued.agent_id = @agent_id
  AND queued.status = 'queued'
ORDER BY queued.created_at ASC, queued.id ASC
LIMIT 1;

-- name: ListQueuedRunClaimFences :many
-- M-769: the same fence as GetClaimFenceBlocker, scoped to one issue so
-- `multica issue runs` can label a queued run with the active run it is
-- waiting behind instead of presenting it as an unexplained stale queue entry.
SELECT
    queued.id AS queued_task_id,
    queued.created_at AS queued_created_at,
    active.id AS active_task_id,
    active.status AS active_status,
    active.started_at AS active_started_at
FROM agent_task_queue queued
JOIN agent_task_queue active
  ON active.agent_id = queued.agent_id
 AND active.id <> queued.id
 AND active.status IN ('dispatched', 'running', 'waiting_local_directory')
 AND active.issue_id = queued.issue_id
WHERE queued.issue_id = @issue_id
  AND queued.status = 'queued';

-- name: GetLatestTerminalTaskStatusForIssue :one
-- M-604: status of the newest terminal run on an issue, so a member comment
-- arriving on a failed card can mark the next run a correction. Triage runs
-- are invisible: a failed triage is not an agent correction. pgx.ErrNoRows
-- when the issue has no terminal run yet.
SELECT status FROM agent_task_queue
WHERE issue_id = $1 AND status IN ('completed', 'failed', 'cancelled')
  AND COALESCE(context->>'type', '') <> 'triage'
ORDER BY COALESCE(completed_at, started_at, dispatched_at, created_at) DESC, id DESC
LIMIT 1;

-- name: ListLinkedIssueIDs :many
-- S3-B2 (M-138): the issues one session may legitimately continue into — the
-- issue's parent and its children, nothing else. Deterministic relevance v1:
-- an explicit parent/child link IS the whole rule, no model judge, and never a
-- sibling or an arbitrary workspace issue. The daemon still runs the resume
-- guards per linked issue (GetLastTaskSession), so a poisoned or retired
-- session can never enter the candidate set.
SELECT i.id FROM issue i WHERE i.parent_issue_id = sqlc.arg(issue_id)
UNION
SELECT p.id FROM issue p JOIN issue c ON c.parent_issue_id = p.id WHERE c.id = sqlc.arg(issue_id);

-- name: HasPendingTaskForIssue :one
-- Returns true if there is a queued or dispatched (but not yet running) task for the issue.
-- Used by the coalescing queue: allow enqueue when a task is running (so
-- the agent picks up new comments on the next cycle) but skip if a pending
-- task already exists (natural dedup).
SELECT count(*) > 0 AS has_pending FROM agent_task_queue
WHERE context->>'wakeup_id' IS NULL AND issue_id = $1 AND status IN ('queued', 'dispatched');

-- name: HasActiveTurnEndRouterTaskForIssue :one
SELECT EXISTS (
    SELECT 1 FROM agent_task_queue
    WHERE issue_id = sqlc.arg('issue_id')
      AND id <> sqlc.arg('source_task_id')
      AND status IN ('queued','deferred','dispatched','running','waiting_local_directory')
) AS exists;

-- name: HasPendingTaskForIssueAndAgentExcludingTriggerComment :one
-- Same as HasPendingTaskForIssueAndAgent, but ignores tasks triggered by the
-- current comment being edited. Edit preview needs this because save cancels
-- that comment's old queued/dispatched tasks before re-computing triggers.
-- Carries the same head_sha dedup key as HasPendingTaskForIssueAndAgent (TEN-356).
SELECT count(*) > 0 AS has_pending FROM agent_task_queue
WHERE context->>'wakeup_id' IS NULL AND issue_id = @issue_id
  AND agent_id = @agent_id
  AND COALESCE((context->>'requested_tier_id')::uuid, CASE WHEN tier_explicit THEN tier_id END, '00000000-0000-0000-0000-000000000000'::uuid) = COALESCE(sqlc.narg('tier_id')::uuid, '00000000-0000-0000-0000-000000000000'::uuid)
  AND (
    status IN ('queued', 'dispatched')
    OR (status = 'deferred' AND context->>'channel_issue_media_pending' = 'true')
  )
  AND trigger_comment_id IS DISTINCT FROM @exclude_trigger_comment_id::uuid
  AND (
    COALESCE(sqlc.narg('head_sha')::text, '') = ''
    OR context->>'head_sha' = sqlc.narg('head_sha')::text
  );

-- name: ListQueuedClaimCandidatesByRuntime :many
-- Returns rows the runtime is authorized to attempt to claim. Status is restricted to
-- 'queued' (in contrast to ListPendingTasksByRuntime which also includes
-- 'dispatched') because dispatched rows are by definition already owned
-- and cannot be re-claimed — including them in the candidate list pads
-- the result with rows that always lose the per-(issue, agent) race in
-- ClaimAgentTask, wasting CPU and a SELECT every poll cycle when the
-- runtime is busy on a long-running task. Backed by the partial index
-- idx_agent_task_queue_claim_candidates so the warm path is cheap.
SELECT atq.* FROM agent_task_queue atq
WHERE atq.runtime_id = $1
  AND atq.status = 'queued'
      AND (atq.context->>'wakeup_id' IS NULL OR EXISTS (SELECT 1 FROM issue_wakeup w WHERE w.id=(atq.context->>'wakeup_id')::uuid AND w.disabled_at IS NULL AND w.revision=(atq.context->>'wakeup_revision')::bigint))
  AND EXISTS (
      -- Keep this authorization fence in sync with ClaimAgentTask.
      SELECT 1
      FROM agent a
      JOIN agent_runtime r ON r.id = atq.runtime_id
      WHERE a.id = atq.agent_id
        -- M-351: a tier-stamped row resolved its runtime at enqueue, so the
        -- agent's current single runtime must not fence it out. Owner and
        -- visibility checks below still apply.
        AND (a.runtime_id = atq.runtime_id OR atq.tier_id IS NOT NULL)
        AND (
            r.visibility = 'public'
            OR r.visibility = 'private'
        )
  )
ORDER BY atq.priority DESC, atq.created_at ASC;

-- name: BlockAgentTask :one
-- S1-A1: running -> blocked ("awaiting human"). Called by the ask/plan submit
-- handler after it inserted the question card / plan-review inbox item, in the
-- same transaction. The CAS on 'running' makes a double submit or a task that
-- already finished a no-op instead of a resurrection. trigger_evidence_kind /
-- _ref_id name the parked card (question_answer / plan_verdict) so the resume
-- task and the UI can find it; the free-text kind needs no migration
-- (established by 184_agent_task_attribution).
UPDATE agent_task_queue
SET status = 'blocked',
    trigger_evidence_kind = sqlc.narg('trigger_evidence_kind'),
    trigger_evidence_ref_id = sqlc.narg('trigger_evidence_ref_id'),
    wait_reason = sqlc.narg('wait_reason')
WHERE id = $1 AND status = 'running'
RETURNING *;

-- name: SetBlockedTaskSession :one
-- S1-A1 park report: the daemon observed the blocked status on its cancel
-- poll, interrupted the local agent, and reports the session it had built so
-- the answer's resume run can continue it. Idempotent by the status CAS — a
-- late report after cancellation/completion matches no row and changes
-- nothing. Session only: work_dir is already on the row from StartTask.
-- Deliberately NOT a terminal transition: no completed_at, no settlement.
UPDATE agent_task_queue
SET session_id = COALESCE(sqlc.narg('session_id'), session_id),
    work_dir = COALESCE(sqlc.narg('work_dir'), work_dir)
WHERE id = $1 AND status = 'blocked'
RETURNING *;

-- M-351: stamp a runtime-less queued tier row on promotion. The fence keeps
-- this a pure capacity upgrade: only a still-queued row with no runtime and
-- no tier stamp moves, so a concurrent stamp or claim wins and this is a
-- no-op for it (0 rows).
-- name: RestampQueuedTierTask :one
UPDATE agent_task_queue
SET runtime_id = @runtime_id,
    model_override = @model_override,
    thinking_level_override = @thinking_level_override,
    service_tier_override = @service_tier_override,
    tier_id = @tier_id,
    tier_member_id = @tier_member_id,
    tier_quality_fallback = @tier_quality_fallback,
    tier_quality_unverified = @tier_quality_unverified,
    is_warm_resume = COALESCE(@is_warm_resume::boolean, FALSE),
    warm_wait_until = @warm_wait_until::timestamptz,
    context = CASE
        WHEN COALESCE(@preset_fallback_reason::text, '') = ''
        THEN COALESCE(context, '{}'::jsonb) - 'preset_fallback_reason'
        ELSE COALESCE(context, '{}'::jsonb) || jsonb_build_object('preset_fallback_reason', @preset_fallback_reason::text)
    END,
    tier_parked = FALSE
WHERE id = @id
  AND status = 'queued'
  AND tier_parked
RETURNING *;

-- M-838: fail a parked auto tier row once the bounded park window expires and
-- no fallback tier can take it. Same CAS shape as RestampQueuedTierTask: only
-- a still-queued parked row moves, so a concurrent restamp or claim wins and
-- this is a no-op (0 rows). The caller posts the explanatory error text as the
-- task's failure message (one issue system comment via HandleFailedTasks).
-- name: FailParkedTierTask :one
UPDATE agent_task_queue
SET status = 'failed',
    completed_at = now(),
    error = @error::text,
    failure_reason = @failure_reason::text,
    prepare_lease_expires_at = NULL
WHERE id = @id
  AND status = 'queued'
  AND tier_parked
RETURNING *;

-- M-351: runtime-less queued rows a tier enqueue left behind when no tier had
-- capacity. One row per (agent) per pass, oldest first, so a single sweep
-- cannot starve one agent behind another's backlog. The caller resolves and
-- stamps via RestampQueuedTierTask, then wakes the stamped runtime's daemon.
-- name: ListRuntimelessTierTasks :many
SELECT DISTINCT ON (atq.agent_id, COALESCE((atq.context->>'requested_tier_id')::uuid, CASE WHEN atq.tier_explicit THEN atq.tier_id END, '00000000-0000-0000-0000-000000000000'::uuid)) atq.*
FROM agent_task_queue atq
JOIN agent a ON a.id = atq.agent_id
WHERE atq.status = 'queued'
  AND atq.tier_parked
  -- M-359: use_tiers=false agents can hold a parked EXPLICIT row (the pick
  -- overrides the single runtime for that run); sweep those too.
  -- M-499 slice 2: a Role is model-free (use_tiers=false) but its tiers come
  -- from the role-keyed index, so its parked auto rows need restamping too.
  AND (a.use_tiers OR atq.tier_explicit OR a.subtype = 'role' OR atq.context->>'requested_preset_id' IS NOT NULL)
ORDER BY atq.agent_id, COALESCE((atq.context->>'requested_tier_id')::uuid, CASE WHEN atq.tier_explicit THEN atq.tier_id END, '00000000-0000-0000-0000-000000000000'::uuid), atq.priority DESC, atq.created_at ASC, atq.id ASC;

-- M-351: workspace-scoped variant of the restamp sweep, run on
-- offline->online flips (heartbeat recovery). Same one-per-agent oldest-first
-- shape; the caller filters nothing else.
-- name: ListRuntimelessTierTasksForWorkspace :many
SELECT DISTINCT ON (atq.agent_id, COALESCE((atq.context->>'requested_tier_id')::uuid, CASE WHEN atq.tier_explicit THEN atq.tier_id END, '00000000-0000-0000-0000-000000000000'::uuid)) atq.*
FROM agent_task_queue atq
JOIN agent a ON a.id = atq.agent_id
WHERE atq.status = 'queued'
  AND atq.tier_parked
  AND (a.use_tiers OR atq.tier_explicit OR a.subtype = 'role' OR atq.context->>'requested_preset_id' IS NOT NULL)
  AND a.workspace_id = $1
ORDER BY atq.agent_id, COALESCE((atq.context->>'requested_tier_id')::uuid, CASE WHEN atq.tier_explicit THEN atq.tier_id END, '00000000-0000-0000-0000-000000000000'::uuid), atq.priority DESC, atq.created_at ASC, atq.id ASC;

-- M-897: runtime-stamped queued rows whose tier may have filled up after
-- enqueue. A task stamped on local-qwen4 at enqueue keeps that runtime stamp
-- while other tiers free up, so it waits behind a full runtime instead of
-- moving. The sweep re-resolves rows that waited past the bounded park window
-- (created_at older than @older_than, or a warm cache window that already
-- expired) and moves the ones whose stamped slot is
-- full but another tier has capacity. Explicit picks (tier_explicit, preset)
-- named their tier and are exempt — same rule as the runtimeless restamp.
-- Bounded LIMIT ordered priority-first: the caller skips an agent's remaining
-- rows for the pass once one of its rows finds no capacity anywhere, so one
-- backlog cannot burn resolution queries for rows that would resolve the same
-- way.
-- name: ListStaleStampedTierTasks :many
SELECT atq.*
FROM agent_task_queue atq
JOIN agent a ON a.id = atq.agent_id
WHERE atq.status = 'queued'
  AND NOT atq.tier_parked
  AND atq.tier_id IS NOT NULL
  AND atq.runtime_id IS NOT NULL
  AND NOT atq.tier_explicit
  AND atq.context->>'requested_preset_id' IS NULL
  AND atq.context->>'requested_tier_id' IS NULL
  AND (a.use_tiers OR a.subtype = 'role')
  AND (
    atq.created_at < @older_than
    -- M-1009: a warm-resume row whose cache window has expired is stale
    -- immediately, however young the row is: past warm_wait_until the pin
    -- no longer protects anything, so the move sweep may re-resolve it
    -- without waiting out the full park window.
    OR (atq.is_warm_resume AND atq.warm_wait_until IS NOT NULL AND atq.warm_wait_until <= now())
  )
ORDER BY atq.priority DESC, atq.created_at ASC, atq.id ASC
LIMIT @limit_n::int;

-- M-897: workspace-scoped variant of the stale-stamped move sweep, run on
-- offline->online flips (heartbeat recovery) alongside the runtimeless sweep.
-- name: ListStaleStampedTierTasksForWorkspace :many
SELECT atq.*
FROM agent_task_queue atq
JOIN agent a ON a.id = atq.agent_id
WHERE atq.status = 'queued'
  AND NOT atq.tier_parked
  AND atq.tier_id IS NOT NULL
  AND atq.runtime_id IS NOT NULL
  AND NOT atq.tier_explicit
  AND atq.context->>'requested_preset_id' IS NULL
  AND atq.context->>'requested_tier_id' IS NULL
  AND (a.use_tiers OR a.subtype = 'role')
  AND a.workspace_id = @workspace_id
  AND (
    atq.created_at < @older_than
    -- M-1009: a warm-resume row whose cache window has expired is stale
    -- immediately, however young the row is: past warm_wait_until the pin
    -- no longer protects anything, so the move sweep may re-resolve it
    -- without waiting out the full park window.
    OR (atq.is_warm_resume AND atq.warm_wait_until IS NOT NULL AND atq.warm_wait_until <= now())
  )
ORDER BY atq.priority DESC, atq.created_at ASC, atq.id ASC
LIMIT @limit_n::int;

-- name: TaskPassedWorkOn :one
-- Whether a run posted a comment on its issue, started another agent run
-- there, or left an enabled wakeup waiting on it: a squad leader run that did
-- none of these ended its squad's chain of handoffs.
SELECT (
    EXISTS (
        SELECT 1 FROM comment c
        WHERE c.issue_id = @issue_id::uuid AND c.source_task_id = @task_id::uuid
    ) OR EXISTS (
        SELECT 1 FROM agent_task_queue t
        WHERE t.issue_id = @issue_id::uuid AND t.delegated_from_task_id = @task_id::uuid
    ) OR EXISTS (
        SELECT 1 FROM issue_wakeup w
        WHERE w.issue_id = @issue_id::uuid AND w.source_task_id = @task_id::uuid AND w.enabled
    )
)::boolean AS passed_on;

-- name: FindRecentActiveTaskForIssueAndAgent :one
-- M-989 rapid-duplicate coalescing: the newest non-terminal task for
-- (issue, agent) created inside the supplied window. Callers merge a human
-- comment into it (planned follow-up) or coalesce a duplicate trigger into it
-- instead of starting a second concurrent run.
SELECT id, status, trigger_evidence_kind, ((context->>'wakeup_id') IS NULL)::boolean AS non_wakeup
FROM agent_task_queue
WHERE issue_id = @issue_id AND agent_id = @agent_id
  AND status IN ('queued', 'dispatched', 'running', 'waiting_local_directory')
  AND created_at > @since
ORDER BY created_at DESC
LIMIT 1;

-- name: ListTimelineTaskStamps :many
-- M-1284: upstream ListIssueTimelineTasks drops the run's stamped tier/model/
-- session to keep the timeline payload compact. Timeline reads look up those
-- columns by task id here so execution-log badges, the header run chip, inline
-- comment runs and session costs match run history.
SELECT id, session_id, model_override, tier_id, tier_member_id,
       tier_explicit, tier_parked, tier_quality_fallback, tier_quality_unverified
FROM agent_task_queue
WHERE id = ANY(sqlc.arg('task_ids')::uuid[]);

-- name: HasActiveTaskForAgentOnIssue :one
-- M-1300 bounded delegated-run handback: true when the agent already has a
-- live run on the issue (queued/deferred/dispatched/running/waiting). Handing
-- the card back to a busy agent would only stack work, so the router
-- suppresses the handback instead.
SELECT EXISTS (
    SELECT 1 FROM agent_task_queue
    WHERE issue_id = sqlc.arg('issue_id')
      AND agent_id = sqlc.arg('agent_id')
      AND status IN ('queued','deferred','dispatched','running','waiting_local_directory')
) AS exists;

-- name: DelegatedHandbackStatsForIssue :one
-- M-1300: cooldown + 24h-cap stats for delegated handbacks on this issue.
-- last_at is the newest delegated_handback run's created_at (NULL when none);
-- recent_count counts delegated_handback runs created in the last 24 hours.
SELECT max(created_at)::timestamptz AS last_at,
       count(*) FILTER (WHERE created_at >= now() - interval '24 hours')::bigint AS recent_count
FROM agent_task_queue
WHERE issue_id = sqlc.arg('issue_id')
  AND context -> 'turn_end_router' ->> 'origin' = 'derived'
  AND context -> 'turn_end_router' ->> 'reason' = 'delegated_handback';
