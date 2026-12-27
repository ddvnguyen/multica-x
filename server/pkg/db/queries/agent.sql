-- name: ListAgents :many
SELECT * FROM agent
WHERE workspace_id = $1 AND archived_at IS NULL AND kind = 'user'
ORDER BY created_at ASC;

-- name: ListActiveAgentAvatars :many
SELECT avatar_url FROM agent
WHERE workspace_id = $1 AND archived_at IS NULL AND kind = 'user';

-- name: ListAllAgents :many
SELECT * FROM agent
WHERE workspace_id = $1 AND kind = 'user'
ORDER BY created_at ASC;

-- name: ListAllAgentsAnyKind :many
-- Every agent row in the workspace, INCLUDING `kind = 'system'` execution
-- carriers (agent builder sessions) that ListAllAgents deliberately hides.
--
-- Only for surfaces that aggregate over raw `agent_task_queue` / task_usage
-- rows, which carry no kind filter of their own: a system carrier runs real
-- tasks and books real usage, so a per-agent rollup returns it whether or not
-- any list endpoint will ever name it. Those surfaces need the full population
-- to decide what to hide (MUL-5409). Do NOT use this to build a user-facing
-- agent list — `kind = 'system'` must stay out of every picker and assignee
-- surface.
SELECT * FROM agent
WHERE workspace_id = $1
ORDER BY created_at ASC;

-- name: GetAgent :one
SELECT * FROM agent
WHERE id = $1;

-- name: GetAgentForUpdate :one
-- Serializes read-modify-write updates to disabled_runtime_skills so two
-- concurrent per-skill toggles cannot overwrite each other.
SELECT * FROM agent
WHERE id = $1
FOR UPDATE;

-- name: LockAgentForTaskEnqueue :one
-- Retry INSERTs resolve their route in a subsequent statement, so lock before
-- that statement takes its snapshot. The workspace fence keeps the lock order
-- compatible with teardown. UpdateAgent waits for this lock before sweeping
-- queued/deferred rows; claims still enforce the current binding.
SELECT a.id FROM agent a
WHERE a.id = $1 AND lock_task_owner_rows(a.id, NULL, NULL)
FOR KEY SHARE OF a;

-- name: GetAgentInWorkspace :one
SELECT * FROM agent
WHERE id = $1 AND workspace_id = $2 AND kind = 'user';

-- name: LockAgentForAutopilotAssignment :one
-- Serializes creating, retargeting, or resuming an active Autopilot with
-- Runtime teardown. Teardown takes FOR UPDATE on this same Agent row before it
-- clears runtime_id and pauses matching Autopilots. FOR SHARE also stabilizes
-- runtime_id and archived_at against concurrent ordinary Agent updates. The
-- shared lock makes the
-- two outcomes exhaustive:
--   * assignment commits first, then teardown sees and pauses it; or
--   * teardown commits first, then assignment re-reads runtime_id=NULL and
--     rejects the active Autopilot.
SELECT * FROM agent
WHERE id = $1 AND workspace_id = $2 AND kind = 'user'
FOR SHARE;

-- name: CreateAgent :one
-- Takes the workspace write fence (see LockWorkspaceForDelete).
INSERT INTO agent (
    workspace_id, name, description, avatar_url, runtime_mode,
    runtime_config, runtime_id, visibility, max_concurrent_tasks, owner_id,
    instructions, custom_env, custom_args, mcp_config, model, thinking_level,
    service_tier, conversation_starters,
    composio_toolkit_allowlist, permission_mode,
    custom_env_sealed, custom_args_sealed, mcp_config_sealed,
    account_mode, account_id, use_tiers,
    subtype, tier_role, implements_role_id
)
SELECT
    $1, $2, $3, $4, $5,
    $6, $7, $8, $9, $10,
    $11, $12, $13, $14, $15, $16,
    $17, COALESCE(sqlc.narg('conversation_starters')::jsonb, '[]'::jsonb),
    sqlc.narg('composio_toolkit_allowlist')::text[],
    COALESCE(sqlc.arg('permission_mode')::text, 'private'),
    sqlc.narg('custom_env_sealed')::bytea, sqlc.narg('custom_args_sealed')::bytea, sqlc.narg('mcp_config_sealed')::bytea,
    COALESCE(sqlc.arg('account_mode')::text, 'default'),
    sqlc.narg('account_id')::uuid,
    COALESCE(sqlc.narg('use_tiers')::boolean, FALSE),
    COALESCE(sqlc.arg('subtype')::text, 'agent'),
    sqlc.narg('tier_role')::text,
    sqlc.narg('implements_role_id')::uuid
WHERE EXISTS (SELECT 1 FROM workspace WHERE workspace.id = $1 FOR KEY SHARE)
RETURNING *;

-- name: CreateAgentBuilder :one
-- One hidden builder agent per creation session. Keeping the execution carrier
-- session-scoped freezes its model/runtime configuration when multiple builder
-- flows are open concurrently, while `kind = 'system'` keeps it out of normal
-- agent lists and assignment surfaces.
--
-- Takes the workspace write fence (see LockWorkspaceForDelete).
INSERT INTO agent (
    workspace_id, name, description, runtime_mode, runtime_config, runtime_id,
    visibility, permission_mode, max_concurrent_tasks, owner_id, instructions,
    custom_env, custom_args, model, kind, system_key
)
SELECT
    @workspace_id, @name, '', @runtime_mode, '{}'::jsonb, @runtime_id,
    'private', 'private', 1, @owner_id, @instructions,
    '{}'::jsonb, '[]'::jsonb, sqlc.narg('model'), 'system', @system_key
WHERE EXISTS (SELECT 1 FROM workspace WHERE workspace.id = @workspace_id FOR KEY SHARE)
RETURNING *;

-- name: LockAgentBuilderCarrierForDelete :one
-- Builder sessions own their hidden execution agent. Deleting the session
-- removes that carrier with everything keyed by it (deleteSystemAgents); the
-- kind guard prevents this cleanup path from ever deleting a user-authored
-- agent. No row means the session's agent is not a carrier.
SELECT id FROM agent
WHERE id = $1 AND kind = 'system' AND system_key LIKE 'agent_builder:%'
FOR UPDATE;

-- name: CountSquadsLedByAgents :one
-- Stands in for squad.leader_id's ON DELETE RESTRICT (MUL-11575): an agent a
-- squad still names as its leader is not deleted. A leader is always an agent
-- of the squad's own workspace (CreateSquad and UpdateSquad resolve it there),
-- so each agent is looked up through the squad workspace index. The lookup is
-- a subquery per agent on purpose: as a join, an array of unknown size makes
-- the generic plan hash the whole squad table.
SELECT COALESCE(sum((
    SELECT count(*) FROM squad s
    WHERE s.workspace_id = a.workspace_id AND s.leader_id = a.id
)), 0)::bigint AS led
FROM agent a
WHERE a.id = ANY(@agent_ids::uuid[]);

-- name: DeleteSystemAgents :exec
-- Deletes system agents with the rows that name them directly; the caller has
-- already deleted their chat sessions and tasks (deleteSystemAgents). These
-- were the agent_skill, daemon_connection and task_token foreign keys' ON
-- DELETE CASCADE (MUL-11575). task_token is also swept by task_id with the
-- tasks; this arm catches a token whose task belongs elsewhere. Every arm uses
-- the index that leads with agent_id. The kind guard keeps a user agent and its
-- rows out of this statement whatever the caller passes.
WITH doomed AS MATERIALIZED (
    SELECT id FROM agent WHERE id = ANY(@agent_ids::uuid[]) AND kind = 'system'
),
deleted_agent_skills AS (
    DELETE FROM agent_skill WHERE agent_id IN (SELECT id FROM doomed)
),
deleted_daemon_connections AS (
    DELETE FROM daemon_connection WHERE agent_id IN (SELECT id FROM doomed)
),
deleted_task_tokens AS (
    DELETE FROM task_token WHERE agent_id IN (SELECT id FROM doomed)
)
DELETE FROM agent WHERE id IN (SELECT id FROM doomed);

-- name: RebindAgentBuilderRuntime :one
-- Re-points a builder carrier at another runtime mid-conversation. The carrier
-- is what SendDirectChatMessage reads to stamp a chat task's runtime_id, so this
-- UPDATE is the only thing that actually moves subsequent replies; the live-draft
-- picker alone never did. model is reset wholesale because model ids are
-- per-runtime — the new runtime resolves its own default instead of inheriting an
-- id it may not serve. The kind/system_key guard mirrors LockAgentBuilderCarrierForDelete so
-- this path can never touch a user-authored agent.
--
-- Callers MUST hold LockChatSessionForRuntimeBind on the owning chat_session for
-- the whole transaction, otherwise a concurrent send can stamp a task with the
-- pre-switch runtime after the pending-task check has already passed (MUL-5163).
--
-- chat_session.runtime_id is deliberately left untouched: the daemon only resumes
-- a stored provider session when chat_session.runtime_id matches the claiming
-- task's runtime (see the chat claim path), so leaving the old pointer in place is
-- exactly what makes the new runtime start a fresh provider session.
UPDATE agent
SET runtime_id = @runtime_id,
    runtime_mode = @runtime_mode,
    model = sqlc.narg('model'),
    updated_at = now()
WHERE id = @id AND kind = 'system' AND system_key LIKE 'agent_builder:%'
RETURNING *;

-- name: UnbindAgentBuilderCarriersWithWorkByRuntime :execrows
-- Retiring one custom runtime instance, and retention GC, keep every Builder
-- conversation its creator can still return to: an active session with a
-- message or a saved configuration. Its carrier becomes unbound (the same state
-- a runtime access revocation leaves) instead of being deleted with the
-- runtime's other system agents, so the session, its draft and its task history
-- survive and the creator picks a runtime they can use before the next message.
-- Archived and untouched sessions match nothing here and are still removed by
-- the system-agent cleanup that follows.
--
-- Callers MUST lock the runtime's system-agent chat sessions first
-- (LockChatSessionsBySystemRuntimeAgents): a Builder send or runtime switch
-- locks the session before the carrier, and taking the carrier first could
-- deadlock with it.
UPDATE agent a
SET runtime_id = NULL, updated_at = now()
WHERE a.runtime_id = @runtime_id
  AND a.kind = 'system'
  AND a.system_key LIKE 'agent_builder:%'
  AND EXISTS (
    SELECT 1 FROM chat_session cs
    WHERE cs.agent_id = a.id
      AND cs.status = 'active'
      AND (
        EXISTS (SELECT 1 FROM chat_message m WHERE m.chat_session_id = cs.id)
        OR EXISTS (SELECT 1 FROM agent_builder_draft d WHERE d.chat_session_id = cs.id)
      )
  );

-- name: UpdateAgent :one
-- composio_toolkit_allowlist is set wholesale: the API layer is responsible
-- for normalising the request payload to either (a) the new slug list — sent
-- here verbatim — or (b) an empty array to explicitly disable Composio.
-- Distinguish "field omitted" (preserve) from "explicit clear" via
-- ClearAgentComposioToolkitAllowlist below, mirroring the
-- thinking_level / mcp_config two-query pattern: COALESCE can't restore NULL.
UPDATE agent SET
    name = COALESCE(sqlc.narg('name'), name),
    description = COALESCE(sqlc.narg('description'), description),
    avatar_url = COALESCE(sqlc.narg('avatar_url'), avatar_url),
    runtime_config = COALESCE(sqlc.narg('runtime_config'), runtime_config),
    runtime_mode = COALESCE(sqlc.narg('runtime_mode'), runtime_mode),
    runtime_id = COALESCE(sqlc.narg('runtime_id'), runtime_id),
    visibility = COALESCE(sqlc.narg('visibility'), visibility),
    permission_mode = COALESCE(sqlc.narg('permission_mode'), permission_mode),
    status = COALESCE(sqlc.narg('status'), status),
    max_concurrent_tasks = COALESCE(sqlc.narg('max_concurrent_tasks'), max_concurrent_tasks),
    instructions = COALESCE(sqlc.narg('instructions'), instructions),
    -- custom_env is written only by UpdateAgentCustomEnv, as a sealed pair.
    custom_args = COALESCE(sqlc.narg('custom_args'), custom_args),
    -- A custom_args write always replaces the sealed sibling too (NULL when
    -- the write is plaintext), so an older sealed value cannot outrank it.
    custom_args_sealed = CASE WHEN sqlc.narg('custom_args')::jsonb IS NULL THEN custom_args_sealed
                              ELSE sqlc.narg('custom_args_sealed')::bytea END,
    -- mcp_config is written as a pair when set_mcp_config is true: a sealed
    -- write stores NULL plaintext, which COALESCE could not express.
    mcp_config = CASE WHEN sqlc.narg('set_mcp_config')::bool THEN sqlc.narg('mcp_config')::jsonb
                      ELSE mcp_config END,
    mcp_config_sealed = CASE WHEN sqlc.narg('set_mcp_config')::bool THEN sqlc.narg('mcp_config_sealed')::bytea
                             ELSE mcp_config_sealed END,
    model = COALESCE(sqlc.narg('model'), model),
    use_tiers = COALESCE(sqlc.narg('use_tiers')::boolean, use_tiers),
    role = COALESCE(sqlc.narg('role'), role),
    subtype = COALESCE(sqlc.narg('subtype'), subtype),
    tier_role = COALESCE(sqlc.narg('tier_role'), tier_role),
    implements_role_id = COALESCE(sqlc.narg('implements_role_id')::uuid, implements_role_id),
    thinking_level = COALESCE(sqlc.narg('thinking_level'), thinking_level),
    service_tier = COALESCE(sqlc.narg('service_tier'), service_tier),
    conversation_starters = COALESCE(sqlc.narg('conversation_starters'), conversation_starters),
    composio_toolkit_allowlist = COALESCE(sqlc.narg('composio_toolkit_allowlist')::text[], composio_toolkit_allowlist),
    tool_details_visibility = COALESCE(sqlc.narg('tool_details_visibility'), tool_details_visibility),
    allow_human_triggered_admin = COALESCE(sqlc.narg('allow_human_triggered_admin')::boolean, allow_human_triggered_admin),
    allow_cross_workspace = COALESCE(sqlc.narg('allow_cross_workspace')::boolean, allow_cross_workspace),
    updated_at = now()
WHERE id = $1
RETURNING *;

-- name: GetAgentToolDetailsReaders :one
-- Who may read the inputs and outputs of the agent's tool calls. Readers is
-- only filled when the agent restricts them: the agent's owner and the
-- workspace's owners and admins. One indexed lookup that costs nothing more
-- for unrestricted agents. GetTaskMessageReportTarget builds the same list
-- for a run's message batches; keep the two in step.
SELECT
    a.tool_details_visibility,
    CASE WHEN a.tool_details_visibility = 'restricted' THEN
        ARRAY(
            SELECT m.user_id FROM member m
            WHERE m.workspace_id = a.workspace_id AND m.role IN ('owner', 'admin')
            UNION
            SELECT a.owner_id WHERE a.owner_id IS NOT NULL
        )
    ELSE '{}'::uuid[] END::uuid[] AS readers
FROM agent a
WHERE a.id = $1;

-- name: ClearAgentComposioToolkitAllowlist :one
-- Explicit NULL-clear for composio_toolkit_allowlist. The COALESCE-based
-- UpdateAgent cannot set the column back to NULL — sending an empty array
-- through there would persist `{}` (still a non-NULL, equivalent to "no
-- toolkits" but distinct from "field never configured"). The API uses this
-- dedicated query when the agent owner removes every toolkit; subsequent
-- dispatch decisions treat NULL identically to `{}` (both -> no overlay).
UPDATE agent SET composio_toolkit_allowlist = NULL, updated_at = now()
WHERE id = $1
RETURNING *;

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

-- name: ClearAgentThinkingLevel :one
-- Explicit NULL-clear for thinking_level. COALESCE-based UpdateAgent cannot
-- set the column back to NULL, so the API layer routes "user picked Default"
-- through this dedicated query.
UPDATE agent SET thinking_level = NULL, updated_at = now()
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

-- name: ClearAgentServiceTier :one
-- Explicit NULL-clear for service_tier. COALESCE-based UpdateAgent cannot
-- set the column back to NULL, so the API routes "Runtime default" here.
UPDATE agent SET service_tier = NULL, updated_at = now()
WHERE id = $1
RETURNING *;

-- name: ClearAgentMcpConfig :one
UPDATE agent SET mcp_config = NULL, mcp_config_sealed = NULL, updated_at = now()
WHERE id = $1
RETURNING *;

-- name: UpdateAgentCustomEnv :one
-- Replaces an agent's custom_env map wholesale. Used by the dedicated
-- env-management endpoint (POST/PUT /api/agents/{id}/env), which is the
-- only post-creation write path for env. UpdateAgent has been stripped
-- of custom_env handling so all env mutations flow through here and the
-- handler's audit-log + **** sentinel guard.
UPDATE agent
SET custom_env = $2, custom_env_sealed = sqlc.narg('custom_env_sealed')::bytea, updated_at = now()
WHERE id = $1
RETURNING *;

-- name: UpdateAgentDisabledRuntimeSkills :one
UPDATE agent
SET disabled_runtime_skills = $2, updated_at = now()
WHERE id = $1
RETURNING *;

-- name: ArchiveAgent :one
UPDATE agent SET archived_at = now(), archived_by = $2, updated_at = now()
WHERE id = $1
RETURNING *;

-- name: ArchiveAgentsByRuntime :many
-- Bulk-archives every active agent bound to any runtime in the given set.
-- Used when revoking a leaving member's runtimes so agents pinned to those
-- runtimes can no longer be assigned new work. Returns the affected rows so
-- the caller can broadcast agent:archived per agent.
--
-- System agents are exempt: they belong to the workspace rather than to the
-- member who happened to create them, and the workspace's entry point runs
-- through one. Archiving Mika because a colleague left would take the default
-- agent away from everyone. Its runtime does go offline with the departure, so
-- it needs rebinding — but it stays visible and recoverable instead of
-- vanishing.
UPDATE agent
SET archived_at = now(), archived_by = @archived_by, updated_at = now()
WHERE runtime_id = ANY(@runtime_ids::uuid[]) AND archived_at IS NULL
  AND (system_key IS NULL OR system_key = '')
RETURNING *;

-- name: ArchiveAgentsByOwner :many
-- Archives every active user agent a departing member owns in the workspace,
-- wherever it runs. ArchiveAgentsByRuntime only reaches the member's own
-- runtimes, so an agent they own on a colleague's public runtime would keep
-- running their instructions and configuration after they are gone. System
-- agents are exempt for the same reason as there; their ownership is handed
-- over instead (TransferProductAgentsOwner).
UPDATE agent
SET archived_at = now(), archived_by = @archived_by, updated_at = now()
WHERE workspace_id = @workspace_id AND owner_id = @owner_id AND archived_at IS NULL
  AND (system_key IS NULL OR system_key = '')
RETURNING *;

-- name: TransferProductAgentsOwner :many
-- Hands the product-defined agents (Mika: kind='user' with a system_key) a
-- departing member owns to another member. They belong to the workspace and
-- are never archived, but their owner decides who may manage them and whose
-- connected apps they use, so a departed owner must not keep them. Builder
-- carriers (kind='system') are personal and are left alone.
UPDATE agent
SET owner_id = @new_owner_id, updated_at = now()
WHERE workspace_id = @workspace_id AND owner_id = @owner_id
  AND kind = 'user' AND system_key IS NOT NULL AND system_key <> ''
RETURNING *;

-- name: ListActiveAgentsByRuntime :many
-- Returns every non-archived agent bound to a runtime. Backs the cascade
-- delete dialog: when DELETE /api/runtimes/:id refuses with
-- runtime_has_active_agents, the response carries this list so the front-end
-- can render exactly the agents that will be unbound if the user confirms,
-- and so the cascade endpoint's expected_active_agent_ids check has a stable
-- snapshot to compare against. Ordered by name for a deterministic display.
SELECT * FROM agent
WHERE runtime_id = $1 AND archived_at IS NULL AND kind = 'user'
ORDER BY name ASC;

-- name: ListActiveAgentsByRuntimeForUpdate :many
-- FOR UPDATE variant used inside the cascade-delete transaction. Locks
-- each currently-active agent row so a concurrent archive/move of one
-- of those rows blocks until our transaction commits. Pair with
-- LockAgentRuntime, which holds the runtime row exclusively to also
-- block FK-validated INSERTs / runtime_id updates that would otherwise
-- add a new agent to the runtime mid-cascade. Together they guarantee
-- that the set we compared against expected_active_agent_ids is stable.
SELECT * FROM agent
WHERE runtime_id = $1 AND archived_at IS NULL AND kind = 'user'
ORDER BY name ASC
FOR UPDATE;

-- name: ListUserAgentIDsByRuntime :many
-- Non-locking companion to ListUserAgentsByRuntimeForUpdate, for callers that
-- must reason about retention GC without taking the teardown's locks.
--
-- Archived rows are included deliberately, and that is the whole point: an
-- archived agent can still own a non-terminal task, and gcRuntime counts those
-- before it will delete a runtime. A read that filtered them would report a
-- runtime as reclaimable when the sweeper is going to skip it.
SELECT id FROM agent
WHERE runtime_id = $1 AND kind = 'user'
ORDER BY id;

-- name: ListUserAgentsByRuntimeForUpdate :many
-- Locks active AND archived user agents before a runtime teardown. Locking only
-- the active snapshot leaves a restore race: an archived row can become active
-- after confirmation and then be silently unbound. Runtime/profile delete
-- locks the parent runtime first (blocking new FK references), then calls this
-- in stable ID order (blocking restore/archive/move on existing rows).
SELECT * FROM agent
WHERE runtime_id = $1 AND kind = 'user'
ORDER BY id
FOR UPDATE;

-- name: ListNonOwnerAgentsByRuntime :many
-- Returns bound agents whose owners lose access under the desired shared_with
-- list, including hidden Builder execution carriers. Runtime-owner agents keep
-- their binding.
SELECT * FROM agent
WHERE runtime_id = @runtime_id
  AND owner_id IS DISTINCT FROM @runtime_owner_id
  AND NOT COALESCE(owner_id = ANY(@shared_with::uuid[]), false)
ORDER BY name ASC;

-- name: ListNonOwnerAgentsByRuntimeForUpdate :many
-- Runtime access-change locking serializes new bindings. NOWAIT avoids waiting
-- behind a writer that already holds an agent and needs the runtime row.
SELECT * FROM agent
WHERE runtime_id = @runtime_id
  AND owner_id IS DISTINCT FROM @runtime_owner_id
  AND NOT COALESCE(owner_id = ANY(@shared_with::uuid[]), false)
ORDER BY id
FOR UPDATE NOWAIT;

-- name: RestoreAgent :one
UPDATE agent SET archived_at = NULL, archived_by = NULL, updated_at = now()
WHERE id = $1
RETURNING *;

-- name: ListAgentTasks :many
-- result is selected as NULL: run history does not return a run's final output,
-- so that column is never read. Every other column is named, in table order,
-- so the handler can convert a row to AgentTaskQueue. A column added to the
-- table must be added here too, and that conversion fails to compile until it
-- is.
SELECT id, agent_id, issue_id, status, priority, dispatched_at, started_at,
       completed_at, NULL::jsonb AS result, error, created_at, context,
       runtime_id, session_id, work_dir, trigger_comment_id, chat_session_id,
       autopilot_run_id, attempt, max_attempts, parent_task_id,
       failure_reason, trigger_summary, force_fresh_session, is_leader_task,
       wait_reason, initiator_user_id, handoff_note, prepare_lease_expires_at,
       squad_id, runtime_mcp_overlay, escalation_for_task_id, fire_at,
       originator_user_id, runtime_connected_apps, coalesced_comment_ids,
       delivered_comment_ids, chat_input_task_id, chat_finalize_deferred_at,
       originator_source, delegated_from_task_id, retry_of_task_id,
       rerun_of_task_id, rule_version_id, trigger_evidence_kind,
       trigger_evidence_ref_id, accountable_user_id, session_rollout_missing,
       retired_session_id, quick_actions_disabled,
       regenerate_quick_actions_for, branch_name, durable_work_dir,
       channel_context_revision, comment_thread_id, cancelled_by_type,
       cancelled_by_id, cancelled_by_name, issue_snapshot, workflow_step,
       usage_squad_id, doc_id, doc_thread_id, doc_comment_id,
       transcript_purged_at, transcript_purged_by, first_dispatched_at,
       account_id, model_override, thinking_level_override,
       service_tier_override, tier_id, tier_parked, tier_explicit,
       tier_quality_fallback, tier_quality_unverified, tier_member_id,
       is_warm_resume, warm_wait_until
FROM agent_task_queue
WHERE agent_id = @agent_id
  -- Apply visibility before LIMIT so hidden fallbacks cannot end a page early.
  -- Keep this predicate in sync with handler.visibleTaskHistory.
  AND NOT (escalation_for_task_id IS NOT NULL AND started_at IS NULL
           AND status IN ('deferred', 'cancelled'))
  AND (created_at, id) < (@before_created_at::timestamptz, @before_id::uuid)
ORDER BY created_at DESC, id DESC
LIMIT @page_limit;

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

-- name: CreateAgentTask :one
-- Fenced against workspace teardown: lock_task_owner_rows (migration 284)
-- locks the owners' workspace rows in the writer's own transaction and returns
-- false once they are gone, so this statement writes no row instead of stranding
-- a task in a workspace that has just been deleted (MUL-5999).
-- head_sha stamps the commit under review into the task's context JSONB so the
-- reviewer-loop dedup (HasPendingTaskForIssueAndAgent) can tell a pending run
-- against an OLD head apart from a fresh request against a NEW head (TEN-356).
-- Empty/absent head_sha leaves context NULL unless fresh_rerun is requested.
-- fresh_rerun disables source session/workdir reuse without losing rerun lineage.
-- Issue-linked tasks never hit quick-create context
-- parsing (parseQuickCreateContext short-circuits on IssueID.Valid), so this
-- key rides harmlessly alongside.
-- id is minted by the application as a UUIDv7 (pkg/dbid) so consecutive
-- enqueues cluster in a narrow contiguous primary-key range instead of
-- scattering across the B-tree. On a table with existing v4 ids, that range
-- is not necessarily the tree's right edge.
-- COALESCE keeps the column's gen_random_uuid() default reachable, so a caller
-- that passes no id still inserts — it just gets a random v4, exactly as before.
-- The same pattern is used by every INSERT listed in pkg/dbid's write table.
-- Workflow handoffs pass their original step and source revision explicitly.
-- extra_context merges caller-owned JSONB keys into the row's context at insert
-- time, so a value that must be visible to the first claim (a failover's
-- inherited wakeup facts, M-699) never races the daemon wakeup that follows
-- the INSERT.
-- A fire_at value admits a durable deferred task outside the pending slot;
-- existing callers omit it and continue to insert queued tasks.
-- Lock the selected agent tuple so a rebind that commits during the owner-fence
-- wait refreshes the runtime used by INSERT. Materialize that locked route once.
-- trigger_comment_id has no foreign key to lean on (MUL-11572): the statement
-- takes FOR KEY SHARE on the comment, as the key did, and writes no row once
-- the comment is gone. The check reads enqueue_agent, so it runs after
-- lock_task_owner_rows has locked the issue: a comment delete holds the issue
-- and then the comment, and locking the comment first would deadlock with it.
WITH enqueue_agent AS MATERIALIZED (
    SELECT a.id, CASE
        WHEN COALESCE(sqlc.narg(tier_parked)::boolean, FALSE) THEN NULL
        WHEN sqlc.narg(tier_id)::uuid IS NOT NULL
          OR sqlc.narg(model_override)::text IS NOT NULL
          OR sqlc.narg(thinking_level_override)::text IS NOT NULL
          OR sqlc.narg(service_tier_override)::text IS NOT NULL
        THEN sqlc.narg(runtime_id)::uuid
        ELSE COALESCE(a.runtime_id, sqlc.narg(runtime_id)::uuid)
    END AS runtime_id
    FROM agent a
    WHERE a.id = sqlc.arg(agent_id)
      AND lock_task_owner_rows(a.id, sqlc.narg(issue_id), CASE
        WHEN COALESCE(sqlc.narg(tier_parked)::boolean, FALSE) THEN NULL
        WHEN sqlc.narg(tier_id)::uuid IS NOT NULL
          OR sqlc.narg(model_override)::text IS NOT NULL
          OR sqlc.narg(thinking_level_override)::text IS NOT NULL
          OR sqlc.narg(service_tier_override)::text IS NOT NULL
        THEN sqlc.narg(runtime_id)::uuid
        ELSE COALESCE(a.runtime_id, sqlc.narg(runtime_id)::uuid)
      END)
    FOR KEY SHARE OF a
)
INSERT INTO agent_task_queue (
    agent_id, runtime_id, issue_id, status, priority, trigger_comment_id,
    coalesced_comment_ids, trigger_summary, force_fresh_session, is_leader_task, handoff_note,
    squad_id, usage_squad_id, context, originator_user_id, accountable_user_id, runtime_mcp_overlay, runtime_connected_apps,
    originator_source, delegated_from_task_id, rule_version_id, rerun_of_task_id, trigger_evidence_kind, trigger_evidence_ref_id,
    model_override, thinking_level_override, service_tier_override, tier_id, tier_member_id,
    tier_parked, tier_explicit,
    tier_quality_fallback, tier_quality_unverified,
    is_warm_resume, warm_wait_until,
    workflow_step, fire_at, id
)
SELECT
    sqlc.arg(agent_id), enqueue_agent.runtime_id, sqlc.narg(issue_id),
    CASE WHEN sqlc.narg(fire_at)::timestamptz IS NULL THEN 'queued' ELSE 'deferred' END,
    sqlc.arg(priority), sqlc.narg(trigger_comment_id),
    COALESCE(sqlc.narg(coalesced_comment_ids)::uuid[], '{}'),
    sqlc.narg(trigger_summary),
    COALESCE(sqlc.narg('force_fresh_session')::boolean, FALSE),
    COALESCE(sqlc.narg('is_leader_task')::boolean, FALSE),
    sqlc.narg(handoff_note),
    sqlc.narg(squad_id),
    sqlc.narg(usage_squad_id),
    NULLIF(CASE
        WHEN COALESCE(sqlc.narg('head_sha')::text, '') <> ''
        THEN jsonb_build_object('head_sha', sqlc.narg('head_sha')::text)
        ELSE '{}'::jsonb
    END || CASE
        WHEN COALESCE(sqlc.narg('fresh_rerun')::boolean, FALSE)
        THEN '{"fresh_rerun":true}'::jsonb
        ELSE '{}'::jsonb
    END || CASE
        WHEN COALESCE(sqlc.narg('was_corrected')::boolean, FALSE)
        THEN '{"was_corrected":true}'::jsonb
        ELSE '{}'::jsonb
    END || CASE
        WHEN sqlc.narg(workflow_handoff_revision)::bigint IS NOT NULL
        THEN jsonb_build_object('workflow_handoff_revision', sqlc.narg(workflow_handoff_revision)::bigint)
        ELSE '{}'::jsonb
    END || CASE
        WHEN request_meta.requested_preset_id IS NOT NULL
        THEN jsonb_build_object('requested_preset_id', request_meta.requested_preset_id,
                                'requested_tier_id', request_meta.requested_tier_id)
        ELSE '{}'::jsonb
    END || CASE
        WHEN request_meta.preset_fallback_reason <> ''
        THEN jsonb_build_object('preset_fallback_reason', request_meta.preset_fallback_reason)
        ELSE '{}'::jsonb
    END || COALESCE(sqlc.narg('extra_context')::jsonb, '{}'::jsonb), '{}'::jsonb),
    sqlc.narg(originator_user_id),
    sqlc.narg(accountable_user_id),
    sqlc.narg(runtime_mcp_overlay),
    sqlc.narg(runtime_connected_apps),
    sqlc.narg(originator_source),
    sqlc.narg(delegated_from_task_id),
    sqlc.narg(rule_version_id),
    sqlc.narg(rerun_of_task_id),
    sqlc.narg(trigger_evidence_kind),
    sqlc.narg(trigger_evidence_ref_id),
    sqlc.narg('model_override')::text,
    sqlc.narg('thinking_level_override')::text,
    sqlc.narg('service_tier_override')::text,
    sqlc.narg('tier_id')::uuid,
    sqlc.narg('tier_member_id')::uuid,
    COALESCE(sqlc.narg('tier_parked')::boolean, FALSE),
    COALESCE(sqlc.narg('tier_explicit')::boolean, FALSE),
    COALESCE(sqlc.narg('tier_quality_fallback')::boolean, FALSE),
    COALESCE(sqlc.narg('tier_quality_unverified')::boolean, FALSE),
    -- M-958: a cache-preserving queue stamp keeps the run pinned to its warm
    -- member until the cache window closes; the claim fence grants the extra
    -- resume_concurrency slots only to rows carrying is_warm_resume.
    COALESCE(sqlc.narg('is_warm_resume')::boolean, FALSE),
    sqlc.narg('warm_wait_until')::timestamptz,
    -- The issue's status as this task is queued: the workflow step it works on (MUL-7420).
    COALESCE(sqlc.narg(workflow_step)::text, (SELECT i.status FROM issue i WHERE i.id = sqlc.narg(issue_id))),
    sqlc.narg(fire_at),
    COALESCE(sqlc.narg('id')::uuid, gen_random_uuid())
FROM enqueue_agent
CROSS JOIN (SELECT sqlc.narg('requested_preset_id')::uuid AS requested_preset_id,
                   sqlc.narg('requested_tier_id')::uuid AS requested_tier_id,
                   COALESCE(sqlc.narg('preset_fallback_reason')::text, '') AS preset_fallback_reason) AS request_meta
WHERE sqlc.narg(trigger_comment_id)::uuid IS NULL OR EXISTS (
    SELECT 1 FROM comment
    WHERE comment.id = sqlc.narg(trigger_comment_id)
      -- Ties the check to the locked enqueue_agent row, so it runs after
      -- lock_task_owner_rows; it filters nothing.
      AND enqueue_agent.id IS NOT NULL
    FOR KEY SHARE
)
RETURNING *;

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

-- name: CreateDeferredChannelIssueTask :one
-- Fenced against workspace teardown: lock_task_owner_rows (migration 284)
-- locks the owners' workspace rows in the writer's own transaction and returns
-- false once they are gone, so this statement writes no row instead of stranding
-- a task in a workspace that has just been deleted (MUL-5999).
-- Channel /issue media resolves after issue creation. Persist the assigned
-- issue task up front for crash safety, but keep it inert until attachment
-- binding settles or the fire_at fallback is promoted by the normal sweeper.
-- trigger_comment_id has no foreign key to lean on (MUL-11572): the statement
-- takes FOR KEY SHARE on the comment, as the key did, and writes no row once
-- the comment is gone. The check reads enqueue_agent, so it runs after
-- lock_task_owner_rows has locked the issue: a comment delete holds the issue
-- and then the comment, and locking the comment first would deadlock with it.
WITH enqueue_agent AS MATERIALIZED (
    SELECT a.id, COALESCE(a.runtime_id, sqlc.narg(runtime_id)::uuid) AS runtime_id
    FROM agent a
    WHERE a.id = sqlc.arg(agent_id)
      AND lock_task_owner_rows(a.id, sqlc.narg(issue_id), COALESCE(a.runtime_id, sqlc.narg(runtime_id)::uuid))
    FOR KEY SHARE OF a
)
INSERT INTO agent_task_queue (
    agent_id, runtime_id, issue_id, status, priority, trigger_comment_id,
    coalesced_comment_ids, trigger_summary, force_fresh_session, is_leader_task, handoff_note,
    squad_id, usage_squad_id, context, originator_user_id, accountable_user_id, runtime_mcp_overlay, runtime_connected_apps,
    originator_source, delegated_from_task_id, rule_version_id, rerun_of_task_id,
    trigger_evidence_kind, trigger_evidence_ref_id, fire_at,
    model_override, thinking_level_override, service_tier_override, tier_id, tier_member_id,
    tier_parked, tier_explicit,
    tier_quality_fallback, tier_quality_unverified,
    is_warm_resume, warm_wait_until,
    workflow_step, id
)
SELECT
    sqlc.arg(agent_id), enqueue_agent.runtime_id, sqlc.narg(issue_id), 'deferred', sqlc.arg(priority), sqlc.narg(trigger_comment_id),
    COALESCE(sqlc.narg(coalesced_comment_ids)::uuid[], '{}'),
    sqlc.narg(trigger_summary),
    COALESCE(sqlc.narg('force_fresh_session')::boolean, FALSE),
    COALESCE(sqlc.narg('is_leader_task')::boolean, FALSE),
    sqlc.narg(handoff_note),
    sqlc.narg(squad_id),
    sqlc.narg(usage_squad_id),
    jsonb_strip_nulls(jsonb_build_object(
        'head_sha', NULLIF(COALESCE(sqlc.narg('head_sha')::text, ''), ''),
        'channel_issue_media_pending', TRUE
    )),
    sqlc.narg(originator_user_id),
    sqlc.narg(accountable_user_id),
    sqlc.narg(runtime_mcp_overlay),
    sqlc.narg(runtime_connected_apps),
    sqlc.narg(originator_source),
    sqlc.narg(delegated_from_task_id),
    sqlc.narg(rule_version_id),
    sqlc.narg(rerun_of_task_id),
    sqlc.narg(trigger_evidence_kind),
    sqlc.narg(trigger_evidence_ref_id),
    @fire_at,
    sqlc.narg('model_override')::text,
    sqlc.narg('thinking_level_override')::text,
    sqlc.narg('service_tier_override')::text,
    sqlc.narg('tier_id')::uuid,
    sqlc.narg('tier_member_id')::uuid,
    COALESCE(sqlc.narg('tier_parked')::boolean, FALSE),
    COALESCE(sqlc.narg('tier_explicit')::boolean, FALSE),
    COALESCE(sqlc.narg('tier_quality_fallback')::boolean, FALSE),
    COALESCE(sqlc.narg('tier_quality_unverified')::boolean, FALSE),
    COALESCE(sqlc.narg('is_warm_resume')::boolean, FALSE),
    sqlc.narg('warm_wait_until')::timestamptz,
    -- The issue's status as this task is queued: the workflow step it works on (MUL-7420).
    (SELECT i.status FROM issue i WHERE i.id = sqlc.narg(issue_id)),
    COALESCE(sqlc.narg('id')::uuid, gen_random_uuid())
FROM enqueue_agent
WHERE sqlc.narg(trigger_comment_id)::uuid IS NULL OR EXISTS (
    SELECT 1 FROM comment
    WHERE comment.id = sqlc.narg(trigger_comment_id)
      -- Ties the check to the locked enqueue_agent row, so it runs after
      -- lock_task_owner_rows; it filters nothing.
      AND enqueue_agent.id IS NOT NULL
    FOR KEY SHARE
)
RETURNING *;

-- name: PromoteDeferredChannelIssueTask :one
-- Early promotion is idempotent at the service layer: a task already promoted
-- by the fire_at sweeper no longer matches and is treated as settled.
UPDATE agent_task_queue
SET status = 'queued', fire_at = now()
WHERE id = $1 AND issue_id IS NOT NULL AND status = 'deferred'
RETURNING *;

-- name: SetDeferredChannelIssueTaskRuntimeOverlay :execrows
-- The issue and its inert media-gated task commit atomically before the optional
-- external overlay is built. Only hydrate the untouched original plan: a comment
-- merge may already have replaced the trigger, attribution, and matching overlay.
UPDATE agent_task_queue
SET runtime_mcp_overlay = sqlc.narg(runtime_mcp_overlay),
    runtime_connected_apps = sqlc.narg(runtime_connected_apps)
WHERE id = @id
  AND status = 'deferred'
  AND context->>'channel_issue_media_pending' = 'true'
  AND trigger_comment_id IS NULL
  AND originator_user_id IS NOT DISTINCT FROM sqlc.narg(expected_originator_user_id)::uuid;

-- name: CreateQuickCreateTask :one
-- Fenced against workspace teardown: lock_task_owner_rows (migration 284)
-- locks the owners' workspace rows in the writer's own transaction and returns
-- false once they are gone, so this statement writes no row instead of stranding
-- a task in a workspace that has just been deleted (MUL-5999).
-- Quick-create tasks have no issue / chat / autopilot link; the entire job
-- description (prompt, requester, workspace) lives in context JSONB. The
-- daemon detects this variant via context.type == "quick_create".
-- The requester who opened the quick-create modal is a direct_human originator
-- and accountable; attribution provenance is stamped so this path is not a
-- NULL-source enqueue bypass (MUL-4302 §2).
WITH enqueue_agent AS MATERIALIZED (
    SELECT a.id, COALESCE(a.runtime_id, sqlc.narg(runtime_id)::uuid) AS runtime_id
    FROM agent a
    WHERE a.id = sqlc.arg(agent_id)
      AND lock_task_owner_rows(a.id, NULL, COALESCE(a.runtime_id, sqlc.narg(runtime_id)::uuid))
    FOR KEY SHARE OF a
)
INSERT INTO agent_task_queue (
    agent_id, runtime_id, issue_id, status, priority, context, usage_squad_id, originator_user_id,
    accountable_user_id, runtime_mcp_overlay, runtime_connected_apps,
    originator_source, trigger_evidence_kind, trigger_evidence_ref_id,
    model_override, thinking_level_override, service_tier_override, tier_id, tier_member_id,
    tier_parked, tier_explicit,
    tier_quality_fallback, tier_quality_unverified,
    id
)
SELECT
    sqlc.arg(agent_id), enqueue_agent.runtime_id, NULL, 'queued', sqlc.arg(priority), sqlc.narg(context),
    sqlc.narg(usage_squad_id),
    sqlc.narg(originator_user_id),
    sqlc.narg(accountable_user_id),
    sqlc.narg(runtime_mcp_overlay),
    sqlc.narg(runtime_connected_apps),
    sqlc.narg(originator_source),
    sqlc.narg(trigger_evidence_kind),
    sqlc.narg(trigger_evidence_ref_id),
    sqlc.narg('model_override')::text,
    sqlc.narg('thinking_level_override')::text,
    sqlc.narg('service_tier_override')::text,
    sqlc.narg('tier_id')::uuid,
    sqlc.narg('tier_member_id')::uuid,
    COALESCE(sqlc.narg('tier_parked')::boolean, FALSE),
    COALESCE(sqlc.narg('tier_explicit')::boolean, FALSE),
    COALESCE(sqlc.narg('tier_quality_fallback')::boolean, FALSE),
    COALESCE(sqlc.narg('tier_quality_unverified')::boolean, FALSE),
    COALESCE(sqlc.narg('id')::uuid, gen_random_uuid())
FROM enqueue_agent
RETURNING *;

-- name: LinkTaskToIssue :exec
-- Fenced against workspace teardown: lock_task_owner_rows (migration 284)
-- locks the owners' workspace rows in the writer's own transaction and returns
-- false once they are gone, so this statement writes no row instead of stranding
-- a task in a workspace that has just been deleted (MUL-5999).
-- Attaches the issue a quick-create task produced back to the task row, once
-- the agent has finished and the issue exists. Guarded by `issue_id IS NULL`
-- so this never overwrites an issue id that was set at task creation (only
-- quick-create tasks land here unset). Fixes the activity row staying on
-- "Creating issue" forever after completion.
UPDATE agent_task_queue
SET issue_id = $2
WHERE id = $1 AND issue_id IS NULL
  AND lock_task_owner_rows(NULL, $2, NULL);

-- name: CreateRetryTask :one
-- Clone an attempt with inherited attribution, planned comments, and input-batch
-- identity. The child earns its own delivered-comment receipt at claim time.
-- Preserve a NULL chat_input_task_id for legacy/channel parents rather than
-- promoting untagged history to the task-owned input path.
--
-- The retry is stamped with the agent's current runtime, as an enqueue is.
-- Claims fence on agent.runtime_id = task.runtime_id, so a retry stamped with a
-- runtime the agent moved off while the parent ran would be claimable by neither
-- daemon (#10717); UpdateAgent re-stamps only rows queued at switch time. An
-- unbound agent keeps the parent's runtime. A retry that moves leaves the
-- parent's session behind: it belongs to the runtime that recorded it, and an
-- attempt that ends before reporting its own would file it under the new one,
-- where the next claim would be told to resume it.
--
-- Keep work_dir for every retry, but clear resume context for unsafe sessions.
-- Keep failure predicates aligned with resumeUnsafeFailureReason and resume lookups.
-- Composio uses the agent owner's connection; originator remains audit provenance.
--
-- Owner-row locks fence workspace teardown. Slot conflicts yield no row instead
-- of aborting the caller's failure transaction; pgx.ErrNoRows means commit the
-- parent transition without a retry. Pending human reruns retain their slot.
--
-- Chat retry priority keeps older input ahead of newer turns. A non-NULL fire_at
-- defers dispatch until promotion. max_attempts optionally persists the effective
-- ceiling; it does not re-enable tasks whose retry budget was disabled.
--
-- The copied trigger_comment_id and chat_session_id have no foreign keys to
-- lean on (MUL-11572): the retry takes FOR KEY SHARE on each, as the keys did,
-- after the owner rows (the CASE fixes that order; a comment delete holds the
-- issue before the comment), and is not written once either is gone. Their
-- deletes clear these columns on the parent, so that only happens in a race.
-- parent_task_id has none either (MUL-11575): FOR KEY SHARE OF p locks the
-- parent after those checks, as every task delete locks the owner rows before
-- the task, and a parent deleted meanwhile (a committed purge page, which does
-- not lock the owner) yields no row.
INSERT INTO agent_task_queue (
    agent_id, runtime_id, issue_id, chat_session_id, autopilot_run_id,
    doc_id, doc_thread_id, doc_comment_id,
    status, priority, trigger_comment_id, coalesced_comment_ids, trigger_summary, context,
    session_id, work_dir,
    attempt, max_attempts, parent_task_id, force_fresh_session, is_leader_task,
    squad_id, usage_squad_id, originator_user_id, accountable_user_id, runtime_mcp_overlay, runtime_connected_apps,
    originator_source, delegated_from_task_id, rule_version_id,
    trigger_evidence_kind, trigger_evidence_ref_id, retry_of_task_id,
    chat_input_task_id, fire_at,
    channel_context_revision, handoff_note, workflow_step,
    model_override, thinking_level_override, service_tier_override, tier_id, tier_member_id,
    tier_parked, tier_explicit,
    tier_quality_fallback, tier_quality_unverified, id
)
SELECT
    p.agent_id, COALESCE(a.runtime_id, p.runtime_id), p.issue_id, p.chat_session_id, p.autopilot_run_id,
    p.doc_id, p.doc_thread_id, p.doc_comment_id,
    CASE WHEN sqlc.narg(fire_at)::timestamptz IS NOT NULL THEN 'deferred' ELSE 'queued' END,
    CASE WHEN p.chat_session_id IS NOT NULL THEN GREATEST(p.priority, 3) ELSE p.priority END,
    p.trigger_comment_id, p.coalesced_comment_ids, p.trigger_summary,
    CASE
        WHEN p.context IS NULL THEN NULL
        ELSE (
            CASE
                WHEN p.started_at IS NULL
                     AND jsonb_typeof(p.context->'wakeup_joined') = 'array'
                THEN (
                    CASE
                        WHEN EXISTS (
                            SELECT 1
                            FROM jsonb_array_elements(p.context->'wakeup_joined') AS e
                            WHERE (e->>'task_id' IS NOT NULL AND e->>'task_id' <> p.id::text)
                               OR (
                                   e->>'task_id' IS NULL
                                   AND EXISTS (
                                       SELECT 1
                                       FROM agent_task_queue gp
                                       WHERE gp.id = COALESCE(p.retry_of_task_id, p.parent_task_id)
                                         AND jsonb_typeof(gp.context->'wakeup_joined') = 'array'
                                         AND EXISTS (
                                             SELECT 1
                                             FROM jsonb_array_elements(gp.context->'wakeup_joined') AS ge
                                             WHERE ge->>'wakeup_id' = e->>'wakeup_id'
                                               AND ge->>'wakeup_revision' = e->>'wakeup_revision'
                                         )
                                   )
                               )
                        )
                        THEN (p.context - 'wakeup_checkin') || jsonb_build_object(
                            'wakeup_joined',
                            (
                                SELECT jsonb_agg(e)
                                FROM jsonb_array_elements(p.context->'wakeup_joined') AS e
                                WHERE (e->>'task_id' IS NOT NULL AND e->>'task_id' <> p.id::text)
                                   OR (
                                       e->>'task_id' IS NULL
                                       AND EXISTS (
                                           SELECT 1
                                           FROM agent_task_queue gp
                                           WHERE gp.id = COALESCE(p.retry_of_task_id, p.parent_task_id)
                                             AND jsonb_typeof(gp.context->'wakeup_joined') = 'array'
                                             AND EXISTS (
                                                 SELECT 1
                                                 FROM jsonb_array_elements(gp.context->'wakeup_joined') AS ge
                                                 WHERE ge->>'wakeup_id' = e->>'wakeup_id'
                                                   AND ge->>'wakeup_revision' = e->>'wakeup_revision'
                                             )
                                       )
                                   )
                            )
                        )
                        ELSE (p.context - 'wakeup_checkin' - 'wakeup_joined')
                    END
                    - CASE
                        WHEN jsonb_typeof(p.context->'wakeup_base_chain') = 'array'
                          OR jsonb_typeof(p.context->'wakeup_chain') = 'array'
                        THEN 'wakeup_chain'
                        ELSE ''
                    END
                    || CASE
                        WHEN jsonb_typeof(p.context->'wakeup_base_chain') = 'array'
                        THEN COALESCE((
                            SELECT CASE WHEN jsonb_array_length(rebuilt) > 0
                                        THEN jsonb_build_object('wakeup_chain', rebuilt)
                                        ELSE '{}'::jsonb END
                            FROM (
                                SELECT COALESCE(jsonb_agg(v ORDER BY ord1, ord2), '[]'::jsonb) AS rebuilt
                                FROM (
                                    SELECT ord1, ord2, v
                                    FROM (
                                        SELECT 0 AS ord1, b.idx::int AS ord2, b.val AS v
                                        FROM jsonb_array_elements(p.context->'wakeup_base_chain') WITH ORDINALITY AS b(val, idx)
                                        UNION ALL
                                        SELECT j.e_idx::int AS ord1, c.c_idx::int AS ord2, c.c_val AS v
                                        FROM jsonb_array_elements(p.context->'wakeup_joined') WITH ORDINALITY AS j(e, e_idx),
                                             LATERAL jsonb_array_elements(
                                                 CASE WHEN jsonb_typeof(j.e->'chain') = 'array' THEN j.e->'chain' ELSE '[]'::jsonb END
                                             ) WITH ORDINALITY AS c(c_val, c_idx)
                                        WHERE (j.e->>'task_id' IS NOT NULL AND j.e->>'task_id' <> p.id::text)
                                           OR (
                                               j.e->>'task_id' IS NULL
                                               AND EXISTS (
                                                   SELECT 1
                                                   FROM agent_task_queue gp
                                                   WHERE gp.id = COALESCE(p.retry_of_task_id, p.parent_task_id)
                                                     AND jsonb_typeof(gp.context->'wakeup_joined') = 'array'
                                                     AND EXISTS (
                                                         SELECT 1
                                                         FROM jsonb_array_elements(gp.context->'wakeup_joined') AS ge
                                                         WHERE ge->>'wakeup_id' = j.e->>'wakeup_id'
                                                           AND ge->>'wakeup_revision' = j.e->>'wakeup_revision'
                                                     )
                                               )
                                           )
                                    ) s
                                    ORDER BY ord1 DESC, ord2 DESC
                                    LIMIT 32
                                ) capped
                            ) t
                        ), '{}'::jsonb)
                        WHEN jsonb_typeof(p.context->'wakeup_chain') = 'array'
                        THEN (
                            COALESCE((
                                SELECT CASE WHEN jsonb_array_length(rebuilt) > 0
                                            THEN jsonb_build_object('wakeup_chain', rebuilt)
                                            ELSE '{}'::jsonb END
                                FROM (
                                    SELECT COALESCE(jsonb_agg(val ORDER BY idx), '[]'::jsonb) AS rebuilt
                                    FROM (
                                        SELECT r.val, r.idx
                                        FROM (
                                            SELECT c.val, c.idx,
                                                   row_number() OVER (PARTITION BY c.val #>> '{}' ORDER BY c.idx DESC) AS rn_from_right
                                            FROM jsonb_array_elements(p.context->'wakeup_chain') WITH ORDINALITY AS c(val, idx)
                                        ) r
                                        LEFT JOIN (
                                            SELECT e->>'wakeup_id' AS wid, count(*) AS cnt
                                            FROM jsonb_array_elements(p.context->'wakeup_joined') AS e
                                            WHERE e->>'wakeup_id' IS NOT NULL
                                              AND NOT (
                                                  (e->>'task_id' IS NOT NULL AND e->>'task_id' <> p.id::text)
                                                  OR (
                                                      e->>'task_id' IS NULL
                                                      AND EXISTS (
                                                          SELECT 1
                                                          FROM agent_task_queue gp
                                                          WHERE gp.id = COALESCE(p.retry_of_task_id, p.parent_task_id)
                                                            AND jsonb_typeof(gp.context->'wakeup_joined') = 'array'
                                                            AND EXISTS (
                                                                SELECT 1
                                                                FROM jsonb_array_elements(gp.context->'wakeup_joined') AS ge
                                                                WHERE ge->>'wakeup_id' = e->>'wakeup_id'
                                                                  AND ge->>'wakeup_revision' = e->>'wakeup_revision'
                                                            )
                                                      )
                                                  )
                                              )
                                            GROUP BY 1
                                        ) s ON s.wid = (r.val #>> '{}')
                                        WHERE s.cnt IS NULL OR r.rn_from_right > s.cnt
                                        ORDER BY r.idx DESC
                                        LIMIT 32
                                    ) capped
                                ) t
                            ), '{}'::jsonb)
                            || COALESCE((
                                SELECT CASE WHEN jsonb_array_length(stripped_ids) > 0
                                            THEN jsonb_build_object('wakeup_legacy_stripped_joins', stripped_ids)
                                            ELSE '{}'::jsonb END
                                FROM (
                                    SELECT COALESCE(jsonb_agg(to_jsonb(e->>'wakeup_id')), '[]'::jsonb) AS stripped_ids
                                    FROM jsonb_array_elements(p.context->'wakeup_joined') AS e
                                    WHERE e->>'wakeup_id' IS NOT NULL
                                      AND NOT (
                                          (e->>'task_id' IS NOT NULL AND e->>'task_id' <> p.id::text)
                                          OR (
                                              e->>'task_id' IS NULL
                                              AND EXISTS (
                                                  SELECT 1
                                                  FROM agent_task_queue gp
                                                  WHERE gp.id = COALESCE(p.retry_of_task_id, p.parent_task_id)
                                                    AND jsonb_typeof(gp.context->'wakeup_joined') = 'array'
                                                    AND EXISTS (
                                                        SELECT 1
                                                        FROM jsonb_array_elements(gp.context->'wakeup_joined') AS ge
                                                        WHERE ge->>'wakeup_id' = e->>'wakeup_id'
                                                          AND ge->>'wakeup_revision' = e->>'wakeup_revision'
                                                    )
                                              )
                                          )
                                      )
                                ) u
                            ), '{}'::jsonb)
                        )
                        ELSE '{}'::jsonb
                    END
                )
                ELSE p.context - 'wakeup_checkin'
            END
            || CASE
                WHEN p.context->>'wakeup_id' IS NOT NULL
                     AND EXISTS (SELECT 1 FROM task_supplement s WHERE s.task_id = p.id)
                THEN '{"wakeup_supplement_inherited":true}'::jsonb
                ELSE '{}'::jsonb
            END
        )
    END,
    CASE WHEN p.failure_reason IS NOT DISTINCT FROM 'codex_semantic_inactivity'
              -- M-918: a usage-policy refusal is refused again when the same
              -- conversation is resumed, so every policy retry starts a fresh
              -- thread (the Freebuff backend creates one when no session is
              -- handed over).
              OR p.failure_reason IS NOT DISTINCT FROM 'prompt_policy_refused'
              OR COALESCE((p.context->>'isolated_session')::boolean, FALSE)
              OR COALESCE(a.runtime_id, p.runtime_id) IS DISTINCT FROM p.runtime_id THEN NULL
         ELSE p.session_id END,
    p.work_dir,
    p.attempt + 1, COALESCE(sqlc.narg(max_attempts)::int, p.max_attempts), p.id,
    p.failure_reason IS NOT DISTINCT FROM 'codex_semantic_inactivity'
        OR p.failure_reason IS NOT DISTINCT FROM 'prompt_policy_refused'
      OR COALESCE((p.context->>'isolated_session')::boolean, FALSE),
    p.is_leader_task,
    p.squad_id,
    p.usage_squad_id,
    p.originator_user_id,
    p.accountable_user_id,
    sqlc.narg(runtime_mcp_overlay),
    sqlc.narg(runtime_connected_apps),
    p.originator_source, p.delegated_from_task_id, p.rule_version_id,
    p.trigger_evidence_kind, p.trigger_evidence_ref_id, p.id,
    p.chat_input_task_id, sqlc.narg(fire_at),
    p.channel_context_revision,
    -- Carried for a wakeup's prompt and a workflow handoff's brief (MUL-7420);
    -- rows from before workflow_step existed may hold a retired assignment note.
    CASE WHEN p.context->>'wakeup_id' IS NOT NULL OR p.workflow_step IS NOT NULL THEN p.handoff_note END,
    -- A retry continues its parent's work, so it keeps the parent's step (MUL-7420).
    p.workflow_step,
    -- M-359: a retry inherits its parent's tier stamp (same slot, unparked —
    -- the inherited runtime is stamped, so no capacity wait applies).
    p.model_override, p.thinking_level_override, p.service_tier_override, p.tier_id, p.tier_member_id,
    FALSE, COALESCE(p.tier_explicit, FALSE),
    COALESCE(p.tier_quality_fallback, FALSE), COALESCE(p.tier_quality_unverified, FALSE),
    -- Named new_task_id, not id: $1 above is the PARENT task's id.
    COALESCE(sqlc.narg('new_task_id')::uuid, gen_random_uuid())
FROM agent_task_queue p
LEFT JOIN agent a ON a.id = p.agent_id
WHERE p.id = $1
  AND CASE WHEN lock_task_owner_rows(p.agent_id, p.issue_id, COALESCE(a.runtime_id, p.runtime_id))
      THEN (p.trigger_comment_id IS NULL OR EXISTS (
                SELECT 1 FROM comment WHERE comment.id = p.trigger_comment_id FOR KEY SHARE
            ))
       AND (p.chat_session_id IS NULL OR EXISTS (
                SELECT 1 FROM chat_session WHERE chat_session.id = p.chat_session_id FOR KEY SHARE
            ))
      ELSE FALSE
  END
FOR KEY SHARE OF p
ON CONFLICT (issue_id, agent_id, (COALESCE((context->>'requested_tier_id')::uuid, CASE WHEN tier_explicit THEN tier_id END, '00000000-0000-0000-0000-000000000000'::uuid)), (COALESCE(comment_thread_id, '00000000-0000-0000-0000-000000000000'::uuid))) WHERE status IN ('queued', 'dispatched')
       OR (status = 'deferred' AND context->>'channel_issue_media_pending' = 'true')
DO NOTHING
RETURNING *;

-- name: SetTaskWorkflowStep :exec
-- Moves a run's workflow step along with a status change the run itself made
-- (MUL-7420). See migration 557.
UPDATE agent_task_queue SET workflow_step = @workflow_step WHERE id = @id;

-- name: CreateManualQuickCreateRetryTask :one
-- A human retry of an issue-less quick-create is a new run, not an automatic
-- retry. It used to hard-code direct_human; M-752 passes the label in so the
-- caller can route the write through the attribution choke point, which stamps
-- agent_run when a machine task credential performs the retry. It preserves the immutable quick-create context JSON
-- (including source_context_id), but deliberately starts a fresh session and
-- records rerun_of_task_id so attribution/reporting can distinguish the human
-- action from CreateRetryTask's retry_of_task_id lineage.
--
-- The caller locks and transfers the pending issue_source_context in the same
-- transaction. lock_task_owner_rows provides the usual workspace-teardown
-- fence; a deleted workspace therefore yields pgx.ErrNoRows and no task. Like
-- CreateRetryTask, the run is stamped with the agent's current runtime (#10717).
INSERT INTO agent_task_queue (
    agent_id, runtime_id, status, priority, context,
    force_fresh_session, is_leader_task, squad_id, usage_squad_id,
    originator_user_id, accountable_user_id,
    runtime_mcp_overlay, runtime_connected_apps,
    originator_source, rerun_of_task_id, delegated_from_task_id, id
)
SELECT
    p.agent_id, COALESCE(a.runtime_id, p.runtime_id), 'queued', p.priority, p.context,
    TRUE, p.is_leader_task, p.squad_id, p.usage_squad_id,
    sqlc.arg(actor_user_id), sqlc.arg(actor_user_id),
    sqlc.narg(runtime_mcp_overlay), sqlc.narg(runtime_connected_apps),
    sqlc.arg(originator_source), p.id, sqlc.narg(delegated_from_task_id), sqlc.arg(new_task_id)
FROM agent_task_queue p
LEFT JOIN agent a ON a.id = p.agent_id
WHERE p.id = sqlc.arg(source_task_id)
  AND p.status = 'failed'
  AND p.issue_id IS NULL
  AND p.chat_session_id IS NULL
  AND p.autopilot_run_id IS NULL
  AND lock_task_owner_rows(p.agent_id, p.issue_id, COALESCE(a.runtime_id, p.runtime_id))
RETURNING *;

-- name: DeleteUnstartedQuickCreateRetryTask :execrows
-- FailTask creates an automatic retry in the same transaction as the parent
-- terminal write. An issue-less source-context retry has no pending-slot
-- unique key, so a competing retry or an already-attached context can make
-- the subsequent attach-authority transfer lose after this row was inserted.
-- Remove only that still-uncommitted child and let the parent's failure commit.
DELETE FROM agent_task_queue
WHERE id = sqlc.arg(task_id)
  AND status IN ('queued', 'deferred')
  AND issue_id IS NULL
  AND chat_session_id IS NULL
  AND autopilot_run_id IS NULL;

-- ============================================================================
-- S1-A1 STATUS SWEEP (migration 588, 'blocked')
--
-- 'blocked' means: the agent's ask/plan parked this task awaiting a human
-- answer; the daemon interrupted the run and reported the session back (park
-- report). It is NOT terminal (GC keeps the parked workdir) and NOT in-flight
-- (the agent slot is released — ReconcileAgentStatus maps it to idle). Every
-- hardcoded status tuple in this file got an explicit decision:
--
--   CANCEL family (include 'blocked'):
--     CancelAgentTasksByIssue, CancelPendingTasksByIssueAndAgent,
--     CancelPendingTasksByIssueAndAgentInThread, CancelAgentTasksByAgent,
--     CancelAgentTasksByTriggerComment, CancelAgentTasksByChatSession,
--     CancelAgentTask, CancelAgentTaskByUser, CancelAgentTaskWithReason.
--     A human cancelling (issue/agent/comment/session/task) frees the parked
--     slot; the service layer also withdraws the task's open question card /
--     cancels its open plan in the same transaction (amendment 3).
--     CancelQueuedAgentTask / CancelQueuedAgentTasksForSession stay
--     queued-only by design (chat queue editing) — a chat task never blocks.
--
--   EXCLUDE 'blocked' (parked by design, not stuck / not executing; the one
--     time-based exception is M-131's ask/plan timeout sweep, which is NOT
--     any query in this file — ListParkedAskPlanSweepCandidates in askplan.sql
--     reaps a parked row only while its card is open / its plan in_review and
--     only past the effective timeout, through this CANCEL family plus the
--     amendment-3 settle, escalating to the project lead):
--     ClaimAgentTask serialization guard, StartAgentTask, LockAgentTaskStartClaim,
--     MarkAgentTaskWaitingLocalDirectory, ReclaimStaleDispatched*,
--     ExtendAgentTaskPrepareLease, FailAgentTask, CompleteAgentTask,
--     RecoverOrphanedTasksForRuntime (amendment 2: never orphaned),
--     FailStaleTasks, ExpireStaleQueuedTasks, FailExpiredRuntimeReconnectRetries,
--     GetLastTaskSession (resume goes through rerun_of_task_id, never the
--     (agent, issue) fallback), CountRunning/HasActive* capacity checks,
--     RefreshAgentStatusFromTasks, chat/channel/squad/wakeup/supplement
--     tuples (chat tasks never block; a blocked issue task holds no chat
--     row). Each site below carries its own one-line decision where the
--     exclusion could surprise a reader.
-- ============================================================================

-- name: CancelAgentTasksByIssue :many
-- Cancels every active task on the issue and returns the affected rows so the
-- caller can reconcile each agent's status and broadcast task:cancelled events
-- (#1587). Prior :exec form silently dropped that info, leaving agents stuck at
-- status="working" with no self-correction. Only issue-deletion cleanup calls
-- this now; a status flip to cancelled/done no longer does (MUL-4465).
--
-- S1-A1: 'blocked' (parked on a human answer, migration 588) is included —
-- deleting the issue withdraws its question cards with it, and a parked task
-- must not outlive its issue. Full sweep table: see the S1-A1 status sweep
-- note above CancelAgentTasksByIssue in the first task-status query.
UPDATE agent_task_queue
SET status = 'cancelled', completed_at = now(), prepare_lease_expires_at = NULL,
    cancelled_by_type = 'system', cancelled_by_id = NULL, cancelled_by_name = NULL
WHERE issue_id = $1 AND status IN ('queued', 'dispatched', 'running', 'waiting_local_directory', 'deferred', 'blocked')
RETURNING *;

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

-- name: CancelPendingTasksByIssueAndAgentInThread :many
-- Cancel only the not-yet-started plan in the selected thread. Other threads
-- retain their queues; running tasks are stopped explicitly through CancelTask.
-- S1-A1: 'blocked' included for the same reason as CancelPendingTasksByIssueAndAgent.
UPDATE agent_task_queue
SET status = 'cancelled', completed_at = now(), prepare_lease_expires_at = NULL,
    cancelled_by_type = 'system', cancelled_by_id = NULL, cancelled_by_name = NULL
WHERE issue_id = $1 AND agent_id = $2
  AND status IN ('queued', 'dispatched', 'deferred', 'blocked')
  AND comment_thread_id IS NOT DISTINCT FROM comment_thread_root_id(sqlc.narg('thread_comment_id')::uuid)
RETURNING *;

-- name: ReassignPendingAgentTasksToRuntime :one
-- Moves an agent's not-yet-dispatched tasks to the runtime it was just rebound
-- to. Claims fence on agent.runtime_id = task.runtime_id (MUL-6697), so a
-- queued or deferred row left on the old runtime is claimable by neither
-- daemon. Deferred rows move too: promotion is per runtime and would otherwise
-- strand them later. Dispatched, running and waiting rows are already held by
-- the old runtime's daemon and stay. Callers hold the agent row FOR UPDATE.
--
-- Same fence-verdict shape as ReassignTasksToRuntime: FenceOk = false must
-- abort the rebind rather than commit a binding with stranded rows.
WITH fence AS MATERIALIZED (
    SELECT lock_task_owner_rows(@agent_id, NULL, @new_runtime_id) AS ok
),
reassigned AS (
    UPDATE agent_task_queue
    SET runtime_id = @new_runtime_id
    WHERE agent_id = @agent_id
      AND status IN ('queued', 'deferred')
      AND runtime_id IS DISTINCT FROM @new_runtime_id
      AND (SELECT ok FROM fence)
    RETURNING id
)
SELECT
    (SELECT ok FROM fence) AS fence_ok,
    (SELECT count(*) FROM reassigned) AS reassigned_tasks;

-- name: CancelAgentTasksByAgent :many
-- Bulk-cancel every active (queued/dispatched/running) task for an agent.
-- Returns the affected rows so callers can broadcast task:cancelled events.
-- Mirrors the shape of CancelAgentTasksByIssue / CancelPendingTasksByIssueAndAgent
-- (also :many + RETURNING + completed_at) so the three sibling cancel paths
-- behave consistently.
-- S1-A1: 'blocked' included — "cancel all tasks for this agent" must free a
-- parked slot too (the service withdraws the open card in the same tx).
UPDATE agent_task_queue
SET status = 'cancelled', completed_at = now(), prepare_lease_expires_at = NULL,
    cancelled_by_type = 'system', cancelled_by_id = NULL, cancelled_by_name = NULL
WHERE agent_id = $1 AND status IN ('queued', 'dispatched', 'running', 'waiting_local_directory', 'deferred', 'blocked')
RETURNING *;

-- name: CancelAgentTasksByTriggerComment :many
-- Cancels active tasks whose planned batch contains the edited/deleted comment.
-- The body may already have been embedded as either the primary trigger or a
-- coalesced input; cancellation prevents an agent from acting on a stale or
-- deleted version. Must run before deletion clears trigger_comment_id.
-- S1-A1: 'blocked' included — a parked question asked from a deleted comment
-- is itself stale; cancelling withdraws its card (service layer, same tx).
-- A task's planned comments are always on the task's own issue, so @issue_id
-- filters nothing out. It lets the scan use the (issue_id, id) index: no index
-- covers coalesced_comment_ids, and callers hold the issue row lock meanwhile.
UPDATE agent_task_queue
SET status = 'cancelled', completed_at = now(), prepare_lease_expires_at = NULL,
    cancelled_by_type = 'system', cancelled_by_id = NULL, cancelled_by_name = NULL,
    context = COALESCE(context, '{}'::jsonb) || jsonb_build_object('comment_change_cancelled_task_id', id::text)
WHERE issue_id = @issue_id
  AND (trigger_comment_id = @comment_id OR @comment_id = ANY(coalesced_comment_ids))
  AND status IN ('queued', 'dispatched', 'running', 'waiting_local_directory', 'deferred', 'blocked')
RETURNING *;

-- name: DetachTasksFromComments :exec
-- Replaces the ON DELETE SET NULL of agent_task_queue.trigger_comment_id for
-- the comments a delete removed (MUL-11572): their runs outlive them as
-- history. Runs after CancelAgentTasksByTriggerComment, which reads the column.
UPDATE agent_task_queue SET trigger_comment_id = NULL
WHERE trigger_comment_id = ANY(@comment_ids::uuid[]);

-- name: CountRunsTakingComment :one
-- Whether a run of the agent on the issue has taken a comment: an active task
-- will act on it (as its trigger or a coalesced / planned input), or any task,
-- finished or not, has already received it (its delivery receipt). A task
-- that ended without ever receiving the comment does not count. The agent
-- question answer path checks it before taking an answer back, so an answer a
-- run already acted on is never withdrawn and asked again (MUL-7067).
SELECT count(*) FROM agent_task_queue
WHERE issue_id = @issue_id
  AND agent_id = @agent_id
  AND (
      (
          (trigger_comment_id = @comment_id OR @comment_id = ANY(coalesced_comment_ids))
          AND status IN ('queued', 'dispatched', 'running', 'waiting_local_directory', 'deferred')
      )
      OR @comment_id = ANY(delivered_comment_ids)
  );

-- name: CancelAgentTasksByChatSession :many
-- Cancels active tasks belonging to a chat session. Called from
-- DeleteChatSession so the daemon doesn't keep running work whose result
-- has nowhere to land. Must run BEFORE the chat_session row is deleted —
-- the FK ON DELETE SET NULL would otherwise nullify chat_session_id and we
-- could no longer reach those tasks.
-- S1-A1: 'blocked' included for family uniformity; chat tasks never park
-- (ask/plan is issue-task only), so the predicate is a no-op for them today.
UPDATE agent_task_queue
SET status = 'cancelled', completed_at = now(), prepare_lease_expires_at = NULL,
    cancelled_by_type = 'system', cancelled_by_id = NULL, cancelled_by_name = NULL
WHERE chat_session_id = $1 AND status IN ('queued', 'dispatched', 'running', 'waiting_local_directory', 'deferred', 'blocked')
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

-- name: CancelProjectMainChatTasksForLeadClear :many
-- Cancels active tasks on a Project's main chat when the owner explicitly
-- clears Lead Agent (lead_agent_id: null) and stamps a durable marker in
-- context so a late cancel-ack or supplement rejection arriving AFTER a
-- subsequent Lead re-bind can only restore undelivered guidance to draft
-- and never re-enqueue stale instructions onto the new Lead.
UPDATE agent_task_queue
SET status = 'cancelled', completed_at = now(), prepare_lease_expires_at = NULL,
    cancelled_by_type = 'system', cancelled_by_id = NULL, cancelled_by_name = NULL,
    context = COALESCE(context, '{}'::jsonb) || '{"project_lead_cleared": true}'::jsonb
WHERE chat_session_id = $1 AND status IN ('queued', 'dispatched', 'running', 'waiting_local_directory', 'deferred')
RETURNING *;

-- name: MarkPendingReceiptsForLeadClear :many
-- Stamps project_lead_cleared onto already-stopped or already-failed turns on
-- a Project's main chat that could still receive a late daemon cancel-ack,
-- supplement ack/reject, or automatic retry (for example between
-- RecoverOrphanedTasksForRuntime / sweeper failing a task and
-- HandleFailedTasks -> MaybeRetryFailedTask, even when the turn has no
-- supplements or all supplements are already delivered). Even if the owner
-- later re-binds Lead A or Lead B before that receipt or auto-retry runs,
-- stale work never restarts: undelivered supplements only restore to draft
-- once and delivered supplements stay in history.
UPDATE agent_task_queue t
SET context = COALESCE(t.context, '{}'::jsonb) || '{"project_lead_cleared": true}'::jsonb
WHERE t.chat_session_id = $1
  AND NOT COALESCE((t.context->>'project_lead_cleared')::boolean, false)
  AND (
      (
          t.status = 'cancelled'
          AND (
              t.chat_finalize_deferred_at IS NOT NULL
              OR EXISTS (
                  SELECT 1 FROM chat_task_supplement s
                  WHERE s.task_id = t.id
                    AND s.status IN ('pending', 'delivering')
              )
          )
      )
      OR (
          t.status = 'failed'
          AND (
              -- Follow migration 456: CreateRetryTask stores both parent_task_id
              -- and retry_of_task_id pointing to the immediate parent. Filtering
              -- on the indexed parent_task_id avoids scanning agent_task_queue per
              -- failed turn, while retry_of_task_id = t.id keeps manual reruns
              -- distinct from automatic retries.
              NOT EXISTS (
                  SELECT 1 FROM agent_task_queue child
                  WHERE child.parent_task_id = t.id
                    AND child.retry_of_task_id = t.id
              )
              OR EXISTS (
                  SELECT 1 FROM chat_task_supplement s
                  WHERE s.task_id = t.id
                    AND s.status IN ('pending', 'delivering')
              )
          )
      )
  )
RETURNING *;

-- name: GetAgentTask :one
SELECT * FROM agent_task_queue
WHERE id = $1;

-- name: ListTaskGCStatuses :many
-- Daemon GC batch lookup. Tasks are authorized through the runtime they ran
-- on (MUL-8154), so the runtime must belong to the workspace and the caller
-- checks its binding. A task with no runtime has no provable executor and
-- reads as not found, matching the single-task gc-check endpoint.
SELECT t.id, t.status, t.completed_at, rt.daemon_id, rt.owner_id
FROM agent_task_queue t
JOIN agent_runtime rt ON rt.id = t.runtime_id
WHERE rt.workspace_id = sqlc.arg('workspace_id')
  AND t.id = ANY(sqlc.arg('task_ids')::uuid[]);

-- name: GetAgentTaskStatus :one
-- Hot-path status polling needs only the task status and the owning agent's
-- workspace for authorization. Keep this independent of optional source links
-- (issue, chat session, autopilot run) so it needs no source-entity lookup.
-- The bound runtime's workspace / daemon / owner ride along (LEFT JOIN: a
-- terminal task outlives a deleted runtime) so the daemon route can enforce
-- runtime ownership without a second round trip (MUL-8154).
SELECT atq.status, a.workspace_id, atq.runtime_id,
       rt.workspace_id AS runtime_workspace_id,
       rt.daemon_id AS runtime_daemon_id,
       rt.owner_id AS runtime_owner_id
FROM agent_task_queue atq
JOIN agent a ON a.id = atq.agent_id
LEFT JOIN agent_runtime rt ON rt.id = atq.runtime_id
WHERE atq.id = $1;

-- name: GetAgentTaskForDelegatedFailureUpdate :one
-- Serializes the idempotent delegated-failure recovery signal for one failed
-- task. FailTask and the stale-task sweepers can converge on the same row; the
-- lock ensures they cannot create two recovery comments/tasks for it.
SELECT * FROM agent_task_queue
WHERE id = $1
FOR UPDATE;

-- name: HasRetryTaskForParent :one
-- Defense-in-depth for the recovery path: a delegated failure with any retry
-- child is still intermediate and must not wake its coordinator.
SELECT count(*) > 0
FROM agent_task_queue
WHERE parent_task_id = $1
  AND status <> 'cancelled';

-- name: GetAgentTaskInWorkspace :one
-- Loads a task only when its owning agent lives in the given workspace.
-- agent_id is NOT NULL on every task row (and every agent delete deletes the
-- agent's tasks first, so the agent always exists), which makes this the
-- universal tenant guard for
-- user-initiated cancellation — independent of which optional source FK
-- (issue / chat_session / autopilot_run) happens to be set. It is what lets
-- run_only autopilot tasks and quick_create tasks (whose issue does not exist
-- yet) be cancelled at all, instead of 404-ing on a missing source FK.
SELECT atq.* FROM agent_task_queue atq
JOIN agent a ON a.id = atq.agent_id
WHERE atq.id = $1 AND a.workspace_id = $2;

-- name: ClaimAgentTask :one
-- Claims the next queued task for an agent on one healthy runtime, enforcing
-- per-(issue, agent) serialization:
-- a task is only claimable when no other task for the same issue AND same agent is
-- already dispatched or running. This allows different agents to work on the same
-- issue in parallel while preventing a single agent from running duplicate tasks.
-- Chat tasks (issue_id IS NULL) use chat_session_id for serialization instead.
-- Doc discussion tasks serialize per (doc, agent), the scope of their session.
-- Quick-create tasks have no issue / chat / autopilot link, so they serialize on
-- "any other quick-create-shaped task" (all four FKs NULL) for the same agent —
-- otherwise a user mashing the create button could fire concurrent quick-creates
-- whose completion lookup would race over "most recent issue by this agent".
UPDATE agent_task_queue
SET status = 'dispatched',
    dispatched_at = now(),
    first_dispatched_at = now(),
    prepare_lease_expires_at = now() + make_interval(secs => @prepare_lease_secs::double precision)
WHERE id = (
    SELECT atq.id FROM agent_task_queue atq
    WHERE atq.agent_id = @agent_id
      AND atq.runtime_id = @runtime_id
      AND atq.status = 'queued'
      AND (atq.context->>'wakeup_id' IS NULL OR EXISTS (SELECT 1 FROM issue_wakeup w WHERE w.id=(atq.context->>'wakeup_id')::uuid AND w.disabled_at IS NULL AND w.revision=(atq.context->>'wakeup_revision')::bigint))
      AND EXISTS (
          SELECT 1
          FROM agent a
          JOIN agent_runtime r ON r.id = atq.runtime_id
          WHERE a.id = atq.agent_id
            -- A task's persisted runtime is not authority after an agent rebind.
            -- M-351: a tier-stamped row resolved its runtime at enqueue, so the
            -- agent's current single runtime must not fence it out. Owner and
            -- visibility checks below still apply.
            AND (a.runtime_id = atq.runtime_id OR atq.tier_id IS NOT NULL)
            -- Queued private-runtime rows are claimable so the handler can
            -- settle an owner mismatch through the existing FailTask path
            -- before daemon delivery. Public runtimes remain shareable across
            -- agent owners; dispatched reclaim keeps its owner fence below.
            AND (
                r.visibility = 'public'
                OR r.visibility = 'private'
            )
            AND r.status = 'online'
      )
      -- An earlier run's daemon is still checking that run's leftover
      -- processes: leave later automatic work queued, holding no capacity,
      -- instead of starting it into the process-cleanup fence. Keep in sync
      -- with TaskHeldByProcessCleanupCheck.
      AND NOT EXISTS (
          SELECT 1 FROM agent_task_queue checking
          WHERE checking.agent_id = atq.agent_id
            AND checking.runtime_id = atq.runtime_id
            AND checking.failure_reason = 'cleanup_unconfirmed'
            AND checking.status = 'failed'
            AND checking.result->>'process_cleanup_confirmed' IS DISTINCT FROM 'true'
            AND (checking.result->>'process_cleanup_check_until')::timestamptz > now()
            AND NOT EXISTS (
                SELECT 1 FROM agent_task_queue manual
                WHERE manual.agent_id = atq.agent_id
                  AND manual.runtime_id = atq.runtime_id
                  AND manual.rerun_of_task_id IS NOT NULL
                  AND manual.retry_of_task_id IS NULL
                  AND manual.created_at > checking.completed_at
                  AND (manual.id = atq.id OR manual.status = 'completed')
            )
      )
      AND NOT EXISTS (
          SELECT 1 FROM agent_task_queue active
          WHERE active.agent_id = atq.agent_id
            -- S1-A1: 'blocked' deliberately NOT in this serialization set — a
            -- parked task holds no executing agent, so the answer's resume task
            -- (same issue+agent) must be claimable while the parked row exists.
            AND active.status IN ('dispatched', 'running', 'waiting_local_directory')
            AND (
              (atq.issue_id IS NOT NULL AND active.issue_id = atq.issue_id)
              OR (atq.chat_session_id IS NOT NULL AND active.chat_session_id = atq.chat_session_id)
              OR (atq.doc_id IS NOT NULL AND active.doc_id = atq.doc_id)
              OR (
                atq.issue_id IS NULL
                AND atq.chat_session_id IS NULL
                AND atq.autopilot_run_id IS NULL
                AND atq.doc_id IS NULL
                AND active.issue_id IS NULL
                AND active.chat_session_id IS NULL
                AND active.autopilot_run_id IS NULL
                AND active.doc_id IS NULL
              )
            )
      )
      -- M-1009: head-of-line capacity fence. The predicates below replicate
      -- TierMemberTaskOverCapacity / TierTaskOverCapacity (model_tier.sql)
      -- per candidate, correlated on the candidate's own tier_member_id /
      -- tier_id, so an over-capacity oldest queued row is skipped in this
      -- same selection instead of being claimed, requeued by the Go fence
      -- in ClaimTask, and starving every claimable row behind it. Counting
      -- semantics are intentionally identical to those queries (active set,
      -- candidate excluded, GREATEST(slots, 1) floor, member enabled gate,
      -- warm burst only while the candidate's cache window is open) — keep
      -- the three in sync by hand. The Go fence stays as the backstop for
      -- dispatches that commit between this snapshot and the claim.
      AND NOT EXISTS (
          SELECT 1 FROM model_tier_member m
          WHERE m.id = atq.tier_member_id
            AND m.enabled
            AND (
                  SELECT count(*) FROM agent_task_queue active
                  WHERE active.tier_member_id = m.id
                    AND active.tier_member_id IS NOT NULL
                    AND active.status IN ('dispatched', 'running', 'waiting_local_directory')
                    AND active.id <> atq.id
                ) >= GREATEST(m.provider_slots, 1)
                     + CASE
                         WHEN atq.is_warm_resume
                           AND (atq.warm_wait_until IS NULL OR atq.warm_wait_until > now())
                         THEN GREATEST(m.resume_concurrency, 0)
                         ELSE 0
                       END
      )
      AND NOT EXISTS (
          SELECT 1 FROM model_tier t
          WHERE t.id = atq.tier_id
            AND t.enabled
            AND atq.tier_member_id IS NULL
            AND (
                  SELECT count(*) FROM agent_task_queue active
                  WHERE active.tier_id = t.id
                    AND active.tier_member_id IS NULL
                    AND active.status IN ('dispatched', 'running', 'waiting_local_directory')
                    AND active.id <> atq.id
                ) >= GREATEST(t.provider_slots, 1)
      )
      -- One chat runs its queue in the order it shows ("Send now" first), so
      -- an older message never passes its chat's head however long it waited.
      -- Same order as the visible-head selector above ListChatMessages.
      AND NOT EXISTS (
          SELECT 1 FROM agent_task_queue ahead
          WHERE ahead.chat_session_id = atq.chat_session_id
            AND ahead.agent_id = atq.agent_id
            AND ahead.runtime_id = atq.runtime_id
            AND ahead.status = 'queued'
            AND (-ahead.priority, ahead.created_at, ahead.id) < (-atq.priority, atq.created_at, atq.id)
      )
    -- One priority level is worth one hour of waiting, so newer higher-priority
    -- work delays an older run but cannot starve it (#8551, #11621). Every row
    -- ages at the same rate, so the order never changes while rows wait and
    -- idx_agent_task_queue_claim_rank can hold it. fire_at is when a deferred
    -- row was released; the time it was held back does not count as waiting.
    ORDER BY (COALESCE(atq.fire_at, atq.created_at) AT TIME ZONE 'UTC') - atq.priority * interval '1 hour', atq.id
    LIMIT 1
    FOR UPDATE SKIP LOCKED
)
RETURNING *;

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

-- name: SetTaskDeliveredCommentIDs :one
-- Replace (rather than append to) the delivery receipt for this claim. A stale
-- dispatched task may be reclaimed by a daemon with different capabilities,
-- so only the ids embedded in the newest response count as delivered. The CAS
-- keeps a stale handler from writing after execution starts, and the subset
-- guard prevents acknowledging an id outside the task's enqueue-time plan.
UPDATE agent_task_queue
SET delivered_comment_ids = @delivered_comment_ids::uuid[],
    context = COALESCE(context, '{}'::jsonb) ||
        jsonb_build_object('delivered_comment_revisions', @delivered_comment_revisions::jsonb)
WHERE id = @task_id
  AND runtime_id = @runtime_id
  AND status = 'dispatched'
  AND started_at IS NULL
  AND dispatched_at = @dispatched_at
  AND trigger_comment_id IS NOT DISTINCT FROM sqlc.narg(expected_trigger_comment_id)::uuid
  AND NOT EXISTS (
      SELECT 1
      FROM unnest(@delivered_comment_ids::uuid[]) AS delivered(id)
      WHERE delivered.id IS NULL
         OR (
             delivered.id IS DISTINCT FROM trigger_comment_id
             AND NOT (delivered.id = ANY(coalesced_comment_ids))
         )
  )
RETURNING delivered_comment_ids;

-- name: SetTaskIssueSnapshot :exec
-- Record the comparable issue state this claim's payload was built from, so the
-- NEXT run this agent takes on the issue can be told whether the issue itself
-- moved. Written for every issue-bound claim, not just comment-backed ones: an
-- assignment run that skips this leaves the following run with no baseline to
-- compare against, which reads as "not compared" and costs an extra issue read.
-- Same CAS as SetTaskDeliveredCommentIDs so a stale handler cannot overwrite a
-- newer reclaim's snapshot, or write one after execution has started.
UPDATE agent_task_queue
SET issue_snapshot = @issue_snapshot
WHERE id = @task_id
  AND runtime_id = @runtime_id
  AND status = 'dispatched'
  AND started_at IS NULL
  AND dispatched_at = @dispatched_at;

-- name: LockTaskClaimGeneration :one
-- Claim finalization holds this row lock while it mints the task token, so a
-- late handler for a superseded claim generation (the task was redelivered,
-- requeued, or started since) cannot deliver a token for it. FOR SHARE blocks
-- a concurrent redelivery's UPDATE until the finalize commits.
SELECT id FROM agent_task_queue
WHERE id = @task_id
  AND runtime_id = @runtime_id
  AND status = 'dispatched'
  AND started_at IS NULL
  AND dispatched_at = @dispatched_at
FOR SHARE;

-- name: RequeueAgentTaskAfterClaimFailure :one
-- Claim finalization (task token + optional comment receipt) failed before any
-- response bytes were written. Return only that exact claim generation to the
-- queue so another poll can retry immediately instead of waiting for stale
-- dispatch recovery. The dispatched_at CAS prevents an old handler from
-- rolling back a newer reclaim.
-- An undelivered claim follows the current binding when returned to the queue.
-- Lock the agent before the task, as the binding transaction does.
WITH enqueue_agent AS MATERIALIZED (
    SELECT a.id, a.runtime_id FROM agent a
    WHERE a.id = (SELECT agent_id FROM agent_task_queue WHERE id = @task_id)
      AND lock_task_owner_rows(a.id, NULL, NULL)
    FOR KEY SHARE OF a
)
UPDATE agent_task_queue AS task
SET status = 'queued',
    runtime_id = COALESCE(enqueue_agent.runtime_id, task.runtime_id),
    dispatched_at = NULL,
    first_dispatched_at = NULL,
    prepare_lease_expires_at = NULL,
    delivered_comment_ids = '{}'
FROM enqueue_agent
WHERE task.id = @task_id
  AND task.agent_id = enqueue_agent.id
  AND task.runtime_id = @runtime_id
  AND task.status = 'dispatched'
  AND task.started_at IS NULL
  AND task.dispatched_at = @dispatched_at
  AND lock_task_owner_rows(task.agent_id, task.issue_id, COALESCE(enqueue_agent.runtime_id, task.runtime_id))
RETURNING task.*;

-- name: ReclaimStaleDispatchedTaskForRuntime :one
-- Re-delivers a task whose previous claim likely succeeded server-side but
-- whose response never reached the daemon. The task is still in `dispatched`
-- with no `started_at`, so the daemon has not acknowledged it via StartTask.
-- Refresh dispatched_at: it is the claim-generation fence for the finalize /
-- requeue CAS. first_dispatched_at is left alone, and a task first dispatched
-- longer ago than the delivery window is no longer redelivered; the sweeper
-- fails it instead (FailUndeliveredDispatchedTasks), so a task whose responses
-- keep getting lost cannot bounce forever (GH #12028).
UPDATE agent_task_queue
SET dispatched_at = now(),
    prepare_lease_expires_at = now() + make_interval(secs => @prepare_lease_secs::double precision)
WHERE id = (
    SELECT atq.id FROM agent_task_queue atq
    WHERE atq.runtime_id = $1
      AND atq.status = 'dispatched'
      AND atq.started_at IS NULL
      AND atq.dispatched_at < now() - make_interval(secs => @claim_recovery_secs::double precision)
      AND (atq.prepare_lease_expires_at IS NULL OR atq.prepare_lease_expires_at < now())
      AND (atq.first_dispatched_at IS NULL
           OR atq.first_dispatched_at >= now() - make_interval(secs => @delivery_window_secs::double precision))
      AND EXISTS (
          -- Keep the dispatched-reclaim owner fence intentionally stricter
          -- than the queued claim carve-out below.
          SELECT 1
          FROM agent a
          JOIN agent_runtime r ON r.id = atq.runtime_id
          WHERE a.id = atq.agent_id
            AND a.runtime_id = atq.runtime_id
            AND (
                r.visibility = 'public'
                OR (
                    r.visibility = 'private'
                    AND (
                        r.owner_id IS NULL
                        OR a.owner_id IS NULL
                        OR r.owner_id = a.owner_id
                        OR a.owner_id = ANY(r.shared_with)
                    )
                )
            )
            AND r.status = 'online'
      )
    ORDER BY atq.priority DESC, atq.dispatched_at ASC
    LIMIT 1
    FOR UPDATE SKIP LOCKED
)
RETURNING *;

-- name: ReclaimStaleDispatchedTasksForRuntimes :many
-- Batch variant of ReclaimStaleDispatchedTaskForRuntime (MUL-4257): re-delivers
-- up to @max_tasks tasks across the whole runtime set in one round trip, so a
-- machine-level batch claim recovers lost-response dispatches for every runtime
-- it hosts without one query per runtime. Same eligibility as the singular
-- query (dispatched, never started, past the recovery window, expired/absent
-- prepare lease, inside the delivery window) and the same dispatched_at
-- refresh. @exclude_task_ids (NULL = none) skips tasks the requesting daemon
-- reported holding, so a recovery claim never hands one back through this
-- path after its lease lapsed; only the runtime filter
-- (= ANY) and the LIMIT (max_tasks instead of 1) differ.
-- MATERIALIZED pins the candidate set so nested-loop rescans cannot exceed
-- max_tasks.
WITH candidates AS MATERIALIZED (
    SELECT atq.id FROM agent_task_queue atq
    WHERE atq.runtime_id = ANY(@runtime_ids::uuid[])
      AND atq.status = 'dispatched'
      AND atq.started_at IS NULL
      AND NOT (atq.id = ANY(COALESCE(@exclude_task_ids::uuid[], '{}'::uuid[])))
      AND atq.dispatched_at < now() - make_interval(secs => @claim_recovery_secs::double precision)
      AND (atq.prepare_lease_expires_at IS NULL OR atq.prepare_lease_expires_at < now())
      AND (atq.first_dispatched_at IS NULL
           OR atq.first_dispatched_at >= now() - make_interval(secs => @delivery_window_secs::double precision))
      AND EXISTS (
          -- Keep the dispatched-reclaim owner fence intentionally stricter
          -- than the queued claim carve-out below.
          SELECT 1
          FROM agent a
          JOIN agent_runtime r ON r.id = atq.runtime_id
          WHERE a.id = atq.agent_id
            AND a.runtime_id = atq.runtime_id
            AND (
                r.visibility = 'public'
                OR (
                    r.visibility = 'private'
                    AND (
                        r.owner_id IS NULL
                        OR a.owner_id IS NULL
                        OR r.owner_id = a.owner_id
                        OR a.owner_id = ANY(r.shared_with)
                    )
                )
            )
            AND r.status = 'online'
      )
    ORDER BY atq.priority DESC, atq.dispatched_at ASC
    LIMIT @max_tasks::int
    FOR UPDATE SKIP LOCKED
)
UPDATE agent_task_queue
SET dispatched_at = now(),
    prepare_lease_expires_at = now() + make_interval(secs => @prepare_lease_secs::double precision)
WHERE id IN (SELECT id FROM candidates)
RETURNING *;

-- name: RecoverUndeliveredDispatchedTasks :many
-- Immediate counterpart of ReclaimStaleDispatchedTasksForRuntimes (GH #12028).
-- A daemon that may have lost a claim response (an uncertain WS claim, a failed
-- HTTP claim) sends the complete list of tasks it holds on its next claim.
-- Every dispatched, never-started task on its daemon-pinned runtimes that is
-- NOT in that list was committed to a response the daemon never processed, so
-- it is redelivered now instead of after the 90s recovery window. The caller
-- passes only runtimes whose daemon_id is this daemon, so no other process can
-- be holding these rows, which is why neither the recovery window nor the
-- prepare lease gates this query. The rest matches the stale reclaim: owner
-- fence, live runtime, delivery window, dispatched_at refresh (claim
-- generation fence), first_dispatched_at untouched.
WITH candidates AS MATERIALIZED (
    SELECT atq.id FROM agent_task_queue atq
    WHERE atq.runtime_id = ANY(@runtime_ids::uuid[])
      AND atq.status = 'dispatched'
      AND atq.started_at IS NULL
      AND NOT (atq.id = ANY(@held_task_ids::uuid[]))
      AND (atq.first_dispatched_at IS NULL
           OR atq.first_dispatched_at >= now() - make_interval(secs => @delivery_window_secs::double precision))
      AND EXISTS (
          -- Same owner fence as the stale-dispatched reclaim.
          SELECT 1
          FROM agent a
          JOIN agent_runtime r ON r.id = atq.runtime_id
          WHERE a.id = atq.agent_id
            AND a.runtime_id = atq.runtime_id
            AND (
                r.visibility = 'public'
                OR (
                    r.visibility = 'private'
                    AND (
                        r.owner_id IS NULL
                        OR a.owner_id IS NULL
                        OR r.owner_id = a.owner_id
                        OR a.owner_id = ANY(r.shared_with)
                    )
                )
            )
            AND r.status = 'online'
      )
    ORDER BY atq.priority DESC, atq.dispatched_at ASC
    LIMIT @max_tasks::int
    FOR UPDATE SKIP LOCKED
)
UPDATE agent_task_queue
SET dispatched_at = now(),
    prepare_lease_expires_at = now() + make_interval(secs => @prepare_lease_secs::double precision)
WHERE id IN (SELECT id FROM candidates)
RETURNING *;

-- name: FailUndeliveredDispatchedTasks :many
-- Fails a dispatched task that has not reached its daemon within the delivery
-- window since it was first dispatched (GH #12028). Reclaim stops redelivering
-- such a task, so without this it would sit dispatched with no visible reason.
-- The latest delivery keeps the same budget as the dispatched branch of
-- FailStaleTasks (dispatch timeout, live prepare lease, runtime reconnect
-- grace), so a task delivered near the end of the window can still start; this
-- query only differs in the reason it records, and the sweeper runs it first. Rows with NULL first_dispatched_at (dispatched before the
-- column existed) are left to FailStaleTasks.
UPDATE agent_task_queue
SET status = 'failed', completed_at = now(),
    error = 'task could not be delivered to its runtime',
    failure_reason = 'timeout',
    prepare_lease_expires_at = NULL
WHERE status = 'dispatched'
  AND started_at IS NULL
  AND first_dispatched_at < now() - make_interval(secs => @delivery_window_secs::double precision)
  AND dispatched_at < now() - make_interval(secs => @dispatch_timeout_secs::double precision)
  AND (prepare_lease_expires_at IS NULL OR prepare_lease_expires_at < now())
  -- Missing runtime (NULL id or row gone) yields no row, so the task fails.
  -- A scalar subquery, unlike EXISTS, cannot become a hashed SubPlan, so
  -- generic plans also look the runtime up by primary key.
  AND COALESCE((
    SELECT r.status = 'online'
      OR COALESCE(r.last_seen_at, r.updated_at) <
         now() - make_interval(secs => @runtime_reconnect_grace_secs::double precision)
    FROM agent_runtime r
    WHERE r.id = agent_task_queue.runtime_id
  ), true)
RETURNING *;

-- name: ExtendAgentTaskPrepareLease :one
-- Keeps a dispatched task protected while the daemon resolves/cache/materializes
-- startup inputs before StartTask. Once the daemon stops extending this short
-- lease, the stale-dispatched reclaim path can recover the task without waiting
-- for a long global recovery window.
UPDATE agent_task_queue
SET prepare_lease_expires_at = now() + make_interval(secs => @lease_secs::double precision)
WHERE id = $1
  AND runtime_id = $2
  AND status IN ('dispatched', 'waiting_local_directory')
  AND started_at IS NULL
RETURNING *;

-- name: LockAgentTaskStartClaim :one
-- Serialize start/replay with reclaim and cancellation. A stale delivery must
-- never start or acknowledge a newer claim, even on the same runtime.
SELECT * FROM agent_task_queue
WHERE id = $1 AND runtime_id = $2 AND dispatched_at = $3
  AND status IN ('dispatched', 'waiting_local_directory', 'running')
FOR UPDATE;

-- name: MarkAgentTaskWaitingLocalDirectory :one
-- Transitions a freshly-dispatched task into 'waiting_local_directory' while
-- the daemon waits for another in-flight task to release the path lock on a
-- project_resource of type local_directory. wait_reason carries a short
-- human-readable hint (typically the contested path) that the UI surfaces
-- alongside the status.
--
-- The CHECK only allows the transition from 'dispatched' so a daemon can't
-- mark an already-running or terminal task as waiting; the
-- StartAgentTaskWithSupplement mutation handles the reverse transition once
-- the lock is acquired.
UPDATE agent_task_queue
SET status = 'waiting_local_directory',
    wait_reason = $2,
    prepare_lease_expires_at = now() + make_interval(secs => @prepare_lease_secs::double precision)
WHERE id = $1 AND status = 'dispatched'
RETURNING *;

-- name: CompleteAgentTask :one
-- session_rollout_missing (MUL-5305): when true the daemon withheld this task's
-- Codex session because its rollout was never written to the store. Forcing
-- session_id NULL and flagging the row happen in THIS terminal transaction so an
-- auto-retry created and woken by the same commit can never observe the bad
-- pointer or a missing gap flag.
--
-- retired_session_id (GH #6066): a session this run abandoned as unresumable.
-- Recorded even on the completed path, because that is exactly the case the
-- resume lookups could not see — a fresh-session retry that SUCCEEDS still has
-- to retire the transcript it retried away from, or an older completed row
-- pointing at the same id resurrects it on the next run.
UPDATE agent_task_queue
SET status = 'completed', completed_at = now(), result = $2,
    session_id = CASE WHEN sqlc.arg('session_rollout_missing') THEN NULL ELSE $3 END,
    work_dir = $4,
    durable_work_dir = COALESCE(sqlc.narg('durable_work_dir'), durable_work_dir),
    branch_name = COALESCE(sqlc.narg('branch_name'), branch_name),
    session_rollout_missing = sqlc.arg('session_rollout_missing'),
    retired_session_id = COALESCE(sqlc.narg('retired_session_id'), retired_session_id),
    prepare_lease_expires_at = NULL
WHERE id = $1 AND status = 'running'
RETURNING *;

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

-- name: GetLastTaskSession :one
-- Find resume context for an agent/issue from completed, failed, or cancelled
-- execution tasks. Manual rerun uses its exact source task instead; its fresh
-- flag also protects older claim handlers during mixed-version deployment.
--
-- S3 (M-669): the optional comment_thread_id narrows the lookup to one
-- comment thread under the thread scope, so a thread resumes only the
-- conversation that belongs to it. Omitted (NULL) keeps the issue-level
-- lookup every caller had before S3, and older servers that never send it
-- keep it too.
--
-- S1-A1: 'blocked' rows are deliberately invisible here — the (agent, issue)
-- fallback must never resurrect a parked session behind the answer's back; a
-- parked task resumes ONLY through its named rerun source (rerun_of_task_id).
--
-- M-1009: the optional runtime_id is a HARD filter — when the claim names the
-- runtime it is about to run on, a session recorded on another runtime can
-- never resume there (its workdir and provider state live on that other
-- host). The optional model is a PREFERENCE only, never a filter: sessions
-- whose prior_model matches sort first, then newest wins as before. The
-- match is the same provider-free canonical comparison the session gate uses
-- (sessionpolicy.CanonicalModelID: trimmed, lowercased, provider prefix up to
-- the last slash stripped — M-1014 replaced the literal lower() equality), so
-- "provider/model" and "model" are the same identity. It only orders the
-- preference: version suffixes still drift, so a miss returns the newest
-- eligible session. Omitted (NULL) keeps the pre-M-1009 lookup.
--
-- Reduce to the newest terminal row per session before applying safety filters;
-- otherwise an older healthy row could revive the same poisoned session.
-- Exclude explicitly retired sessions even when clean older rows still name them.
-- Triage and quick_create sessions must never cross into execution or vice versa.
--
-- Keep failure-reason and text guards aligned with GetLastChatTaskSession and
-- resumeUnsafeFailureReason. Text guards protect legacy or unclassified rows.
-- Resume overflow can leave no session ID, so its timestamp excludes earlier
-- sessions until a later healthy terminal row restores eligibility.
WITH retired_sessions AS (
    SELECT DISTINCT r.retired_session_id AS session_id
    FROM agent_task_queue r
    WHERE r.agent_id = $1 AND r.issue_id = $2
      AND COALESCE(r.context->>'type', '') NOT IN ('triage', 'quick_create')
      AND r.retired_session_id IS NOT NULL
), resume_overflow_at AS (
    SELECT MAX(COALESCE(t.completed_at, t.started_at, t.dispatched_at, t.created_at)) AS at
    FROM agent_task_queue t
    WHERE t.agent_id = $1 AND t.issue_id = $2
      AND COALESCE(t.context->>'type', '') NOT IN ('triage', 'quick_create')
      AND t.status = 'failed'
      AND (
        COALESCE(t.failure_reason, '') = 'codex_resume_oversized'
        OR (COALESCE(t.error, '') ILIKE '%thread/resume failed%' AND COALESCE(t.error, '') ILIKE '%token too long%')
      )
), latest_per_session AS (
    SELECT DISTINCT ON (t.session_id)
        t.session_id, t.work_dir, t.runtime_id, t.status, t.failure_reason,
        -- Counts in the adapter summary are not upstream HTTP statuses.
        -- Keep this pattern aligned with taskfailure.WithoutCodebuddyProtocolSummary.
        regexp_replace(COALESCE(t.error, ''), '^\[codebuddy protocol: exit_code=-?[0-9]+ stdout_bytes=[0-9]+ stderr_bytes=[0-9]+ event_count=[0-9]+ invalid_event_count=[0-9]+ assistant_event_count=[0-9]+ tool_use_count=[0-9]+ saw_result=(true|false) result_is_error=(true|false) result_bytes=[0-9]+ last_assistant_bytes=[0-9]+ scanner_error=(true|false)\]$', '', 'gn') AS error,
        t.started_at, t.issue_snapshot,
        COALESCE(t.completed_at, t.started_at, t.dispatched_at, t.created_at) AS terminal_at,
        -- S1 (M-667): per-run context telemetry + resolved model, persisted in
        -- result JSONB by new daemons (zero schema migration). Failed/cancelled
        -- rows carry no result JSONB, so these read the zero value and the
        -- session gate treats context/model as unknown (age gate still applies).
        -- Non-null by construction: sqlc must emit plain int64/string, never a
        -- nullable that a NULL result row would fail to scan into.
        COALESCE(CASE WHEN t.result->>'last_context_tokens' ~ '^[0-9]+$' THEN (t.result->>'last_context_tokens')::bigint ELSE 0 END, 0)::bigint AS last_context_tokens,
        -- A non-numeric value would abort the whole claim: only digits
        -- survive. The daemon only writes ints, so this guards hand-edited
        -- rows, not a live path.
        -- Resolved model precedence: the exact model the daemon stamped on the
        -- run, else the task's override, else the agent's current model. The
        -- stamp is exact for new daemons; the fallbacks only date old rows.
        COALESCE(NULLIF(t.result->>'model', ''), NULLIF(t.model_override, ''), NULLIF(a.model, ''), '')::text AS prior_model
    FROM agent_task_queue t
    JOIN agent a ON a.id = t.agent_id
    WHERE t.agent_id = $1 AND t.issue_id = $2
      AND COALESCE(t.context->>'type', '') NOT IN ('triage', 'quick_create')
      AND t.session_id IS NOT NULL
      AND t.status IN ('completed', 'failed', 'cancelled')
    ORDER BY t.session_id, COALESCE(t.completed_at, t.started_at, t.dispatched_at, t.created_at) DESC
)
-- status, started_at and issue_snapshot ride along because the row this query
-- picks IS the run whose context the next turn continues, and both of a claim's
-- deltas must be measured from THAT run rather than from whichever run started
-- last (MUL-7344). status is what says the run actually delivered its prompt to
-- the provider: this query deliberately accepts failed and cancelled rows so
-- their SESSION stays resumable, but such a row may have died before the agent
-- ever ran, and its snapshot would then describe an issue the session never
-- saw. The two are not always the same row: this query skips poisoned
-- and retired sessions, so it can legitimately return an OLDER run than the
-- newest one. Measuring against the newest one would then tell an agent whose
-- resumed memory predates an edit that the issue is unchanged.
-- terminal_at rides along for S3-B2 (M-138): the seeded-session decision needs
-- to know how long the session has been idle (cache warm vs cold) and whether
-- a summary beside the session is younger than the run that ended it.
SELECT session_id, work_dir, runtime_id, status, started_at, issue_snapshot, terminal_at, last_context_tokens, prior_model FROM latest_per_session
WHERE session_id NOT IN (SELECT session_id FROM retired_sessions)
  -- M-1009: hard runtime key. Judged on the per-session row (after
  -- latest_per_session), like the retired set above: a session whose newest
  -- run happened elsewhere is not resumable on this claim's runtime even if
  -- an older run of it once ran here.
  AND (
    sqlc.narg('runtime_id')::uuid IS NULL
    OR runtime_id = sqlc.narg('runtime_id')::uuid
  )
  -- S3 (M-669): thread membership is judged here, after latest_per_session, so
  -- a newer run of the same session from outside the thread (no comment, or
  -- another thread) still decides whether that session is safe to resume.
  AND (
    sqlc.narg('comment_thread_id')::uuid IS NULL
    OR EXISTS (
      SELECT 1 FROM agent_task_queue m
      WHERE m.agent_id = $1 AND m.issue_id = $2
        AND m.session_id = latest_per_session.session_id
        AND m.comment_thread_id = sqlc.narg('comment_thread_id')::uuid
        AND COALESCE(m.context->>'type', '') <> 'triage'
    )
  )
  AND (
    status IN ('completed', 'cancelled')
    OR (
      status = 'failed'
      AND COALESCE(failure_reason, '') NOT IN ('iteration_limit', 'agent_fallback_message', 'codex_semantic_inactivity', 'agent_error.context_overflow', 'codex_resume_oversized', 'opencode_clock_skew', 'prompt_policy_refused')
      -- Older daemons also labeled an explicit provider filter api_invalid_request.
      -- Only override the generic 400 guard; independent history failures still apply.
      AND CASE WHEN error ILIKE '%400%' AND error ILIKE '%invalid_request_error%'
               THEN error ~* $filter$(?:^|[^a-z0-9_])(?:finish_reason|reason|code)["']?\s*[:=]\s*(?:"content_filter"|'content_filter'|content_filter(?:$|[\s"')},;\]]))$filter$
                    AND NOT starts_with(lower(error), 'claude ended the turn with stop_reason=refusal')
               ELSE COALESCE(failure_reason, '') <> 'api_invalid_request'
          END
      AND NOT (COALESCE(error, '') ILIKE '%image dimensions exceed max allowed size%' AND COALESCE(error, '') ILIKE '%image.source.base64.data%')
      -- A provider credential-resolution failure ("Could not resolve
      -- authentication method...") is deterministic on resume: the missing
      -- api_key / auth_token / header is baked into the session's provider
      -- state, so replaying it reproduces the same provider error forever. It
      -- is classified agent_error.unknown (resume-safe), so this text guard is
      -- the only thing that keeps a wedged issue from resuming the same dead
      -- session on its next trigger — there is no daemon upgrade to wait for.
      -- Keep in sync with ResumeUnsafeFailure and GetLastChatTaskSession.
      -- The phrase itself lives in taskfailure.AuthMethodUnresolved, which the
      -- daemon's in-turn fresh-session retry reads (GH #6777). This guard stays
      -- because it is the only protection for rows an older daemon wrote.
      AND NOT (COALESCE(error, '') ILIKE '%could not resolve authentication method%')
      AND NOT (COALESCE(error, '') ~* 'must not be empty|must be non-?empty|must have non-?empty|non-?empty content|cannot be empty|should not be empty'
               AND COALESCE(error, '') ~* 'role[^a-z0-9]{0,2}assistant|assistant message|message at position|messages\.[0-9]|messages\[[0-9]')
      -- MUL-8188: a runtime that names its own transcript invalid (Kiro panics
      -- with "invalid conversation history received" on every prompt) replays
      -- the same failure on every resume. Mirrors taskfailure.UnresumableHistory.
      AND NOT (COALESCE(error, '') ILIKE '%invalid conversation history%')
      -- A request over the model's input token limit ("~1234567 input tokens,
      -- but <model> supports up to 1000000 tokens") is rebuilt from the same
      -- transcript on resume. Per-minute quotas worded the same way are rate
      -- limits, not a full window. Mirrors taskfailure.InputTokensOverModelLimit.
      AND NOT (COALESCE(error, '') ~* '[0-9][0-9,]*\s+input tokens\y.{0,200}\ysupports up to\s+[0-9][0-9,]*\s+tokens\y'
               AND COALESCE(error, '') !~* 'per minute|rate limit|rate_limit_error|(^|[^0-9a-z])(tpm|rpm)([^0-9a-z]|$)')
    )
  )
  -- MUL-5722: a resume that overflowed the reader names no session, so it can
  -- only be excluded by time, not by matching the failed row. Drop every
  -- session whose last terminal activity predates the newest such failure: one
  -- of them IS the oversized thread, and the row that would tell us which is
  -- exactly the row that could not be written. Anything that terminated after
  -- the overflow is the fresh thread that replaced it, so this un-blocks itself
  -- as soon as one succeeds.
  AND (
    (SELECT at FROM resume_overflow_at) IS NULL
    OR terminal_at > (SELECT at FROM resume_overflow_at)
  )
-- M-1009: model-match preference first (see header comment), then the
-- newest eligible session exactly as before. A NULL or unmatched model
-- therefore changes nothing for callers that pass neither key.
ORDER BY
  CASE
    WHEN sqlc.narg('model')::text IS NOT NULL
     AND btrim(regexp_replace(lower(btrim(prior_model)), '^.*/', '')) =
         btrim(regexp_replace(lower(btrim(sqlc.narg('model')::text)), '^.*/', ''))
    THEN 0 ELSE 1
  END,
  terminal_at DESC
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

-- name: GetLatestTaskRolloutMissing :one
-- Reports whether the most recent terminal task for (agent_id, issue_id)
-- withheld its Codex session because the rollout was missing (MUL-5305). When
-- true, GetLastTaskSession fell back to an older session, so the next run must
-- disclose that the most recent turn's context could not be carried over. Any
-- later task that records a real session resets this to FALSE by being the new
-- most-recent row, so the disclosure fires once and then clears.
--
-- Triage and quick_create runs are excluded for the same reason GetLastTaskSession
-- excludes them (MUL-7189 §5.6, MUL-11508), and the two must agree: this query
-- only reports whether THAT one fell back.
SELECT COALESCE(session_rollout_missing, FALSE) FROM agent_task_queue
WHERE agent_id = $1 AND issue_id = $2
  AND COALESCE(context->>'type', '') NOT IN ('triage', 'quick_create')
  AND status IN ('completed', 'failed')
  AND started_at IS NOT NULL
ORDER BY COALESCE(completed_at, started_at, dispatched_at, created_at) DESC
LIMIT 1;

-- name: GetLatestChatTaskRolloutMissing :one
-- Chat-session counterpart of GetLatestTaskRolloutMissing (MUL-5305): reports
-- whether the most recent terminal task on this chat session withheld its Codex
-- session because the rollout was missing. When true the next chat claim resumed
-- an older session (or none), so it must disclose the continuity gap.
SELECT COALESCE(session_rollout_missing, FALSE) FROM agent_task_queue
WHERE chat_session_id = sqlc.arg('chat_session_id')
  AND (
    sqlc.narg('agent_id')::uuid IS NULL
    OR agent_id = sqlc.narg('agent_id')::uuid
  )
  AND (
    sqlc.narg('channel_context_revision')::bigint IS NULL
    OR COALESCE(channel_context_revision, 1) = sqlc.narg('channel_context_revision')::bigint
  )
  AND status IN ('completed', 'failed')
  AND started_at IS NOT NULL
ORDER BY COALESCE(completed_at, started_at, dispatched_at, created_at) DESC
LIMIT 1;

-- name: FailAgentTask :one
-- Marks a task as failed. session_id and work_dir are merged via COALESCE so
-- if the agent already established a real session before failing (e.g. it
-- crashed mid-conversation, was cancelled, or hit a tool error) the resume
-- pointer is preserved on the task row. The next chat task can then fall
-- back to GetLastChatTaskSession and continue the conversation instead of
-- silently starting over.
--
-- failure_reason is a coarse classifier consumed by the auto-retry path;
-- 'agent_error' is the safe default when the daemon doesn't supply one.
--
-- session_rollout_missing (MUL-5305): when true the daemon withheld this task's
-- Codex session (its rollout was missing). Force session_id NULL — overriding
-- the COALESCE that would otherwise preserve a stale mid-flight pin — and flag
-- the row, in the SAME transaction that creates and wakes the auto-retry, so the
-- retry can never claim the bad pointer or miss the continuity gap.
UPDATE agent_task_queue
SET status = 'failed',
    completed_at = now(),
    error = $2,
    failure_reason = COALESCE(sqlc.narg('failure_reason'), 'agent_error'),
    session_id = CASE WHEN sqlc.arg('session_rollout_missing') THEN NULL ELSE COALESCE(sqlc.narg('session_id'), session_id) END,
    work_dir = COALESCE(sqlc.narg('work_dir'), work_dir),
    durable_work_dir = COALESCE(sqlc.narg('durable_work_dir'), durable_work_dir),
    branch_name = COALESCE(sqlc.narg('branch_name'), branch_name),
    session_rollout_missing = sqlc.arg('session_rollout_missing'),
    retired_session_id = COALESCE(sqlc.narg('retired_session_id'), retired_session_id),
    result = COALESCE(sqlc.narg('result')::jsonb, result),
    prepare_lease_expires_at = NULL
WHERE id = $1 AND status IN ('dispatched', 'running', 'waiting_local_directory')
RETURNING *;

-- name: UpdateAgentTaskSession :exec
-- Pins the resume pointer mid-flight so a daemon crash leaves a usable
-- session_id/work_dir on the task row. No-op if the task is no longer
-- in dispatched/running. waiting_local_directory tasks have no session yet
-- so this query intentionally skips them.
--
-- A row the user just cancelled accepts the pin too, but only while its
-- session slot is still empty (GH #6340). The pin is asynchronous — for Codex
-- it waits for the rollout to reach the store — so a cancel landing in that
-- window used to drop the session id for good, and the cancelled turn's
-- context with it. Filling an EMPTY slot on the run's own row is exactly what
-- the mid-flight pin is for; the `session_id IS NULL` guard is what keeps this
-- from being an overwrite, and completed/failed rows stay untouchable so a
-- straggler goroutine can never contradict a terminal report.
UPDATE agent_task_queue
SET session_id = COALESCE(sqlc.narg('session_id'), session_id),
    work_dir  = COALESCE(sqlc.narg('work_dir'), work_dir)
WHERE id = $1
  AND (
    status IN ('dispatched', 'running')
    OR (status = 'cancelled' AND session_id IS NULL)
  );

-- name: RecoverOrphanedTasksForRuntime :many
-- Called by the daemon at startup. Atomically fails any dispatched/running/
-- waiting_local_directory task that the prior incarnation of this runtime
-- owned but did not finalize. Returns the failed rows so callers can hand
-- them to the auto-retry path. waiting_local_directory rows are included
-- because the daemon holding the path lock is the same process that just
-- died — without us, the row would sit waiting forever.
--
-- S1-A1: 'blocked' deliberately EXCLUDED (Architect amendment 2) — a parked
-- task is parked by design, not an orphan of a dead daemon. It survives the
-- restart so the human can still answer; the answer's resume task then starts
-- fresh if the park report never recorded a session (documented degradation).
UPDATE agent_task_queue
SET status = 'failed',
    completed_at = now(),
    error = 'daemon restarted while task was in flight',
    failure_reason = 'runtime_recovery',
    wait_reason = NULL,
    prepare_lease_expires_at = NULL
WHERE runtime_id = $1 AND status IN ('dispatched', 'running', 'waiting_local_directory')
RETURNING *;

-- name: FailStaleTasks :many
-- Fails tasks stuck in dispatched/running beyond the given thresholds.
--
-- Each branch pairs a wall-clock deadline with a task-appropriate liveness
-- signal, so the sweeper only kills tasks whose owning daemon is no longer
-- proving it is alive:
--
--   * Dispatched: `prepare_lease_expires_at` is refreshed every 15s by the
--     daemon between claim and StartTask (see startTaskPrepareLeaseExtender).
--     A live lease excludes the row. An expired lease may fail immediately on
--     an online runtime, but a disconnected runtime gets the same reconnect
--     grace as a running task.
--
--   * Running: no per-task lease is renewed once StartTask fires, so we key
--     off the runtime instead. An online runtime is alive; an offline one is
--     given the full reconnect grace counted from `agent_runtime.last_seen_at`,
--     which every offline transition stamps with the last moment the runtime
--     was known alive. A running task is not killed until that grace has
--     elapsed, even when its own wall-clock timeout elapsed earlier. This keeps
--     healthy multi-hour work alive through a network partition.
--
-- Liveness is agent_runtime.status, never heartbeat age: last_seen_at is not
-- a heartbeat clock for online rows (MUL-10946).
--
-- The daemon-dead case is recovered immediately when that daemon restarts via
-- RecoverOrphanedTasksForRuntime. Until then, this query and
-- FailTasksForOfflineRuntimes share the same bounded reconnect grace.
--
-- runtime_id IS NULL: a running row with no runtime is by definition not
-- proving liveness, so the wall clock is allowed to fire — same shape as
-- the legacy pure-wall-clock behavior for that (rare / historical) case.
--
-- Runtime liveness is read with correlated scalar subqueries, one primary-key
-- lookup per timed-out task. Written as EXISTS / NOT EXISTS under OR, a generic
-- plan may turn them into hashed SubPlans, each built from a Seq Scan of every
-- agent_runtime row on the platform. No row (NULL runtime_id or a deleted
-- runtime) counts as not alive. last_seen_at falls back to the NOT NULL
-- updated_at, so the subquery result is never NULL when the row exists.
--
-- waiting_local_directory rows are intentionally excluded: the daemon owns
-- the wait (with its own ctx-driven timeout) and a legitimate queue ahead of
-- this task can exceed the dispatch / running timeouts without being
-- "stuck". If the daemon dies, RecoverOrphanedTasksForRuntime reclaims
-- those rows at restart.
--
-- S1-A1: 'blocked' also excluded — a parked task waits for a human, not for
-- a liveness signal; no wall clock may reap it. Cancellation is the only exit
-- besides the answer/verdict re-queue.
UPDATE agent_task_queue
SET status = 'failed', completed_at = now(), error = 'task timed out',
    failure_reason = 'timeout',
    prepare_lease_expires_at = NULL
WHERE (
    status = 'dispatched'
    AND dispatched_at < now() - make_interval(secs => @dispatch_timeout_secs::double precision)
    AND (prepare_lease_expires_at IS NULL OR prepare_lease_expires_at < now())
    AND COALESCE((
      SELECT r.status = 'online'
        OR COALESCE(r.last_seen_at, r.updated_at) <
           now() - make_interval(secs => @runtime_reconnect_grace_secs::double precision)
      FROM agent_runtime r
      WHERE r.id = agent_task_queue.runtime_id
    ), true)
  )
   OR (
    status = 'running'
    AND started_at < now() - make_interval(secs => @running_timeout_secs::double precision)
    AND NOT COALESCE((
      SELECT r.status = 'online'
           OR COALESCE(r.last_seen_at, r.updated_at) >=
             now() - make_interval(secs => @runtime_reconnect_grace_secs::double precision)
      FROM agent_runtime r
      WHERE r.id = agent_task_queue.runtime_id
    ), false)
  )
RETURNING *;

-- name: ExpireStaleQueuedTasks :many
-- Expire queued work only when the task has waited beyond reconnect grace AND
-- its runtime has been offline for longer than that grace (last_seen_at on an
-- offline row is the last moment it was known alive). Online runtimes keep
-- their queues regardless of length. Missing runtime references are handled
-- defensively.
--
-- runtime_offline retries have a separate reconnect expiry policy and are exempt.
-- Select bounded victims with SKIP LOCKED, then re-check status and liveness in
-- the update so concurrent claims cannot be overwritten.
WITH victims AS (
    SELECT id FROM agent_task_queue
    WHERE status = 'queued' AND context->>'wakeup_id' IS NULL
      AND created_at < now() - make_interval(secs => @reconnect_grace_secs::double precision)
      AND (
          runtime_id IS NULL
          OR NOT EXISTS (
              SELECT 1 FROM agent_runtime r WHERE r.id = agent_task_queue.runtime_id
          )
          OR EXISTS (
              SELECT 1 FROM agent_runtime r
              WHERE r.id = agent_task_queue.runtime_id
                AND r.status <> 'online'
                AND COALESCE(r.last_seen_at, r.updated_at) <
                    now() - make_interval(secs => @reconnect_grace_secs::double precision)
          )
      )
      AND NOT EXISTS (
          SELECT 1 FROM agent_task_queue retry_parent
          WHERE retry_parent.id = agent_task_queue.parent_task_id
            AND retry_parent.failure_reason = 'runtime_offline'
      )
    ORDER BY created_at ASC
    LIMIT @max_per_tick::int
    FOR UPDATE SKIP LOCKED
)
UPDATE agent_task_queue t
SET status = 'failed',
    completed_at = now(),
    error = 'runtime unavailable while task was queued',
    failure_reason = 'queued_expired',
    prepare_lease_expires_at = NULL
FROM victims v
WHERE t.id = v.id
  AND t.status = 'queued'
  AND t.created_at < now() - make_interval(secs => @reconnect_grace_secs::double precision)
  AND (
      t.runtime_id IS NULL
      OR NOT EXISTS (SELECT 1 FROM agent_runtime r WHERE r.id = t.runtime_id)
      OR EXISTS (
          SELECT 1 FROM agent_runtime r
          WHERE r.id = t.runtime_id
            AND r.status <> 'online'
            AND COALESCE(r.last_seen_at, r.updated_at) <
                now() - make_interval(secs => @reconnect_grace_secs::double precision)
      )
  )
  AND NOT EXISTS (
      SELECT 1 FROM agent_task_queue retry_parent
      WHERE retry_parent.id = t.parent_task_id
        AND retry_parent.failure_reason = 'runtime_offline'
  )
RETURNING t.*;

-- name: FailExpiredRuntimeReconnectRetries :many
-- A runtime_offline retry waits in deferred until its runtime returns healthy.
-- Give that recovery state a bounded exit: after one full reconnect grace,
-- fail it with a non-retryable reason so issues, agents, and runtime GC can
-- converge. A runtime that is healthy when this query runs wins the race and
-- remains deferred for the next daemon poll to promote. The parent join is the
-- lineage discriminator; provider backoff and other deferred task types are
-- intentionally excluded.
WITH victims AS (
    SELECT retry.id
    FROM agent_task_queue retry
    JOIN agent_task_queue parent ON parent.id = retry.parent_task_id
    WHERE retry.status = 'deferred'
      AND retry.fire_at < now() - make_interval(secs => @reconnect_grace_secs::double precision)
      AND parent.failure_reason = 'runtime_offline'
      AND NOT EXISTS (
          SELECT 1 FROM agent_runtime runtime
          WHERE runtime.id = retry.runtime_id
            AND runtime.status = 'online'
      )
    ORDER BY retry.fire_at, retry.created_at
    LIMIT @max_per_tick::int
    FOR UPDATE OF retry SKIP LOCKED
)
UPDATE agent_task_queue AS retry
SET status = 'failed',
    completed_at = now(),
    error = 'runtime did not reconnect within the configured grace period',
    failure_reason = 'runtime_reconnect_timeout',
    wait_reason = NULL,
    prepare_lease_expires_at = NULL
FROM victims
WHERE retry.id = victims.id
  AND retry.status = 'deferred'
  AND retry.fire_at < now() - make_interval(secs => @reconnect_grace_secs::double precision)
  AND EXISTS (
      SELECT 1 FROM agent_task_queue parent
      WHERE parent.id = retry.parent_task_id
        AND parent.failure_reason = 'runtime_offline'
  )
  AND NOT EXISTS (
      SELECT 1 FROM agent_runtime runtime
      WHERE runtime.id = retry.runtime_id
        AND runtime.status = 'online'
  )
RETURNING retry.*;

-- name: CancelAgentTask :one
-- Automatic cancellation without an explicit persisted failure reason. Unlike
-- CancelAgentTaskByUser, this deliberately leaves recovery inputs replayable.
-- S1-A1: 'blocked' included so any cancel of a parked task frees the slot.
UPDATE agent_task_queue
SET status = 'cancelled', completed_at = now(), prepare_lease_expires_at = NULL,
    cancelled_by_type = 'system', cancelled_by_id = NULL, cancelled_by_name = NULL
WHERE id = $1 AND status IN ('queued', 'dispatched', 'running', 'waiting_local_directory', 'deferred', 'blocked')
RETURNING *;

-- name: CancelAgentTaskByUser :one
-- An explicit user cancellation is a terminal acknowledgement for any
-- delegated-failure recovery signal planned into this task. Server-initiated
-- cancellations keep using CancelAgentTask / CancelAgentTaskWithReason so a
-- stale plan, claim failure, or other automatic repair can still be replayed.
-- S1-A1: 'blocked' included — this is the human "cancel a parked task" path
-- (amendment 3); the service withdraws the task's open card / cancels its open
-- plan in the same transaction.
UPDATE agent_task_queue AS task
SET status = 'cancelled',
    completed_at = now(),
    prepare_lease_expires_at = NULL,
    cancelled_by_type = sqlc.arg('cancelled_by_type'),
    cancelled_by_id = sqlc.narg('cancelled_by_id'),
    cancelled_by_name = sqlc.narg('cancelled_by_name'),
    context = CASE
      WHEN task.trigger_comment_id IS NULL
       AND COALESCE(cardinality(task.coalesced_comment_ids), 0) = 0 THEN task.context
      ELSE COALESCE(task.context, '{}'::jsonb) || jsonb_build_object(
        'cancelled_comment_revisions', COALESCE((
          SELECT jsonb_object_agg(c.id::text, c.revision)
          FROM comment c
          JOIN issue i ON i.id = c.issue_id AND i.workspace_id = c.workspace_id
          WHERE i.id = task.issue_id
            AND (c.id = task.trigger_comment_id OR c.id = ANY(task.coalesced_comment_ids))
        ), '{}'::jsonb))
    END,
    delivered_comment_ids = CASE
      -- Chat and ordinary issue tasks almost never carry a delegated-failure
      -- recovery signal. Only validate recovery lineage after the cheap
      -- comment shape probe finds a possible recovery signal.
      WHEN task.trigger_comment_id IS NULL
       AND COALESCE(cardinality(task.coalesced_comment_ids), 0) = 0
        THEN task.delivered_comment_ids
      WHEN NOT EXISTS (
        SELECT 1
        FROM comment recovery_signal
        WHERE (
            recovery_signal.id = task.trigger_comment_id
            OR recovery_signal.id = ANY(task.coalesced_comment_ids)
        )
          AND recovery_signal.author_type = 'system'
          AND recovery_signal.type = 'progress_update'
          AND recovery_signal.source_task_id IS NOT NULL
      ) THEN task.delivered_comment_ids
      ELSE (
        SELECT COALESCE(array_agg(DISTINCT receipt.id), '{}')::uuid[]
        FROM unnest(array_cat(
            task.delivered_comment_ids,
            ARRAY(
                SELECT recovery.id
                FROM comment recovery
                JOIN agent_task_queue failed ON failed.id = recovery.source_task_id
                JOIN agent_task_queue source ON source.id = failed.delegated_from_task_id
                WHERE (
                    recovery.id = task.trigger_comment_id
                    OR recovery.id = ANY(task.coalesced_comment_ids)
                )
                  AND recovery.author_type = 'system'
                  AND recovery.type = 'progress_update'
                  AND recovery.source_task_id IS NOT NULL
                  AND failed.status = 'failed'
                  AND failed.delegated_from_task_id IS NOT NULL
                  AND failed.autopilot_run_id IS NULL
                  AND failed.trigger_evidence_kind IS DISTINCT FROM 'delegated_failure'
                  AND source.autopilot_run_id IS NULL
                  AND source.issue_id = task.issue_id
                  AND source.agent_id = task.agent_id
                  AND recovery.issue_id = source.issue_id
            )
        )) AS receipt(id)
      )
    END
WHERE task.id = $1
  AND task.status IN ('queued', 'dispatched', 'running', 'waiting_local_directory', 'deferred', 'blocked')
RETURNING task.*;

-- name: SetAgentTaskBranchName :exec
-- Records the delivered branch on a CANCELLED task. Needed because the daemon
-- finalizes its worktree (committing whatever the agent produced) BEFORE it
-- learns the task was cancelled, so the branch exists but the cancel path has
-- no result payload to carry it. Without this the branch is real and
-- completely undiscoverable from the UI.
--
-- Never overwrites a name already recorded by a complete/fail callback, and
-- never touches any OTHER terminal state: the daemon acks on every terminal
-- status it observes, so a late or replayed ack from a stale run could
-- otherwise write its branch into a completed/failed row whose own callback —
-- the authoritative channel for those states — recorded nothing. status is
-- stable once terminal, so this CAS cannot race a legitimate write.
UPDATE agent_task_queue
SET branch_name = COALESCE(branch_name, sqlc.arg('branch_name'))
WHERE id = sqlc.arg('id') AND status = 'cancelled';

-- name: SetAgentTaskDurableWorkDir :exec
-- Records the durable replacement for a disposable worktree on a CANCELLED
-- task. The daemon only sends this after Finalize confirms the task worktree
-- is gone. As with branch_name, the status CAS rejects stale acknowledgements
-- and COALESCE makes replays idempotent.
UPDATE agent_task_queue
SET durable_work_dir = COALESCE(durable_work_dir, sqlc.arg('durable_work_dir'))
WHERE id = sqlc.arg('id') AND status = 'cancelled';

-- name: IsTaskSessionRetired :one
-- Whether any run of this agent explicitly retired session_id. The
-- manual-retry claim path resumes from its exact source task instead of
-- GetLastTaskSession / the chat pointer, so it must consult the retired set
-- itself; without this a retry of an older, resume-safe failed run revives a
-- session a later run already proved undrivable (MUL-8188). Session ids are
-- opaque runtime-issued ids, so (agent, session) identifies the transcript
-- whether the runs were issue or chat tasks.
SELECT EXISTS (
    SELECT 1 FROM agent_task_queue r
    WHERE r.agent_id = sqlc.arg('agent_id')
      AND r.retired_session_id = sqlc.arg('session_id')::text
) AS retired;

-- name: SetAgentTaskRetiredSessionIDIfCancelled :execrows
-- Cancel-ack companion to CompleteAgentTask/FailAgentTask's retired_session_id
-- (MUL-8188). A resumed run that produced no output at all before it was
-- cancelled is the signature of a session the runtime cannot drive (Kiro
-- loaded the transcript, then hung on the first prompt). Without this the
-- cancelled row kept the session resumable and every later trigger re-entered
-- the same hang. Same status CAS and never-overwrite rule as the other
-- cancel-ack writes; the row count tells the caller whether it applied.
UPDATE agent_task_queue
SET retired_session_id = COALESCE(retired_session_id, sqlc.arg('retired_session_id'))
WHERE id = sqlc.arg('id') AND status = 'cancelled';

-- name: SetAgentTaskErrorIfEmpty :exec
-- Companion to SetAgentTaskBranchName for the cancel-ack path. A cancelled
-- worktree task whose Finalize ABORTED has no branch to deliver — the error
-- text carrying the preserved-worktree path is the only pointer to the agent's
-- work, and the cancel flow discarded the rest of the result. A user-initiated
-- cancel leaves error NULL, so filling it here never overwrites a reason
-- recorded by a fail callback or the claim gate; the status CAS keeps a late
-- ack from stamping an error onto a completed/failed row (see
-- SetAgentTaskBranchName above).
UPDATE agent_task_queue
SET error = sqlc.arg('error'),
    failure_reason = COALESCE(failure_reason, sqlc.arg('failure_reason'))
WHERE id = sqlc.arg('id') AND (error IS NULL OR error = '') AND status = 'cancelled';

-- name: CancelAgentTaskWithReason :one
-- Cancels a task AND records why, for cancellations the user did not ask for.
--
-- CancelAgentTaskByUser leaves error/failure_reason NULL because the user knows
-- why. A server-initiated refusal is the opposite: without a persisted reason
-- the run surfaces as an unexplained "cancelled", and the only trace is a 4xx
-- in a daemon log the user never sees. Retrying cannot help either (the task is
-- refused for a durable reason), so this terminal state carries its explanation.
-- S1-A1: 'blocked' included for the same free-the-parked-slot reason.
UPDATE agent_task_queue
SET status = 'cancelled',
    completed_at = now(),
    error = sqlc.arg('error'),
    failure_reason = sqlc.arg('failure_reason'),
    prepare_lease_expires_at = NULL,
    cancelled_by_type = 'system',
    cancelled_by_id = NULL,
    cancelled_by_name = NULL
WHERE id = sqlc.arg('id') AND status IN ('queued', 'dispatched', 'running', 'waiting_local_directory', 'deferred', 'blocked')
RETURNING *;

-- name: CancelQueuedAgentTask :one
-- Queue editing is a compare-and-set: never cancel a task that the daemon
-- promoted between the user's click and this statement.
UPDATE agent_task_queue
SET status = 'cancelled', completed_at = now(), prepare_lease_expires_at = NULL,
    cancelled_by_type = sqlc.arg('cancelled_by_type'),
    cancelled_by_id = sqlc.narg('cancelled_by_id'),
    cancelled_by_name = sqlc.narg('cancelled_by_name')
WHERE id = sqlc.arg('id')
  AND chat_session_id = sqlc.arg('chat_session_id')
  AND status = 'queued'
RETURNING *;

-- name: CancelPendingAgentTask :one
-- Cancels a still-unclaimed queued or deferred task (such as a backed-off
-- network retry) during Lead Agent swap when the incoming Lead cannot take
-- over the turn.
UPDATE agent_task_queue
SET status = 'cancelled', completed_at = now(), prepare_lease_expires_at = NULL,
    cancelled_by_type = sqlc.arg('cancelled_by_type'),
    cancelled_by_id = sqlc.narg('cancelled_by_id'),
    cancelled_by_name = sqlc.narg('cancelled_by_name')
WHERE id = sqlc.arg('id')
  AND chat_session_id = sqlc.arg('chat_session_id')
  AND status IN ('queued', 'deferred')
RETURNING *;

-- name: CancelQueuedAgentTasksForSession :many
-- Clear only positional follow-ups. The first visible task is current even
-- when it has not been claimed yet, so an all-queued session must preserve its
-- priority/FIFO head. Keep this selector in lockstep with the visible-head
-- invariant documented above ListChatMessages in chat.sql.
WITH head AS MATERIALIZED (
  SELECT candidate.id
  FROM agent_task_queue AS candidate
  WHERE candidate.chat_session_id = $1
    AND candidate.status IN ('queued', 'dispatched', 'running', 'waiting_local_directory', 'deferred')
    AND candidate.regenerate_quick_actions_for IS NULL
  ORDER BY
    CASE
      WHEN candidate.status IN ('dispatched', 'running', 'waiting_local_directory') THEN 0
      WHEN candidate.status = 'deferred' THEN 1
      ELSE 2
    END,
    candidate.priority DESC,
    candidate.created_at ASC,
    candidate.id ASC
  LIMIT 1
)
UPDATE agent_task_queue AS queued
SET status = 'cancelled', completed_at = now(), prepare_lease_expires_at = NULL,
    cancelled_by_type = 'system', cancelled_by_id = NULL, cancelled_by_name = NULL
WHERE queued.chat_session_id = $1
  AND queued.status = 'queued'
  AND queued.id IS DISTINCT FROM (SELECT id FROM head)
  AND queued.autopilot_run_id IS NULL
  AND NOT EXISTS (
    SELECT 1 FROM chat_message m
    WHERE m.task_id = queued.id
      AND m.role = 'user'
      AND m.message_kind IN ('project_checkin', 'project_kickoff')
  )
RETURNING queued.*;

-- name: ListQueuedTasksForSessionByAgent :many
SELECT t.*,
       COALESCE(
         (SELECT m.message_kind FROM chat_message m
          WHERE m.task_id = COALESCE(t.chat_input_task_id, t.id) AND m.role = 'user'
          ORDER BY m.created_at ASC, m.id ASC LIMIT 1),
         ''
       )::text AS message_kind
FROM agent_task_queue t
WHERE t.chat_session_id = $1
  AND t.agent_id = $2
  AND t.status IN ('queued', 'deferred')
ORDER BY t.priority DESC, t.created_at ASC, t.id ASC
FOR UPDATE OF t;

-- name: ReassignQueuedChatTaskToAgent :one
-- The new runtime comes from an agent read before the caller's transaction, so
-- it may have been unbound and deleted since. The EXISTS checks take FOR KEY
-- SHARE on the new agent and runtime, the locks the dropped agent_id and
-- runtime_id foreign keys took (MUL-11577), so the move either waits for a
-- concurrent delete of either row or writes nothing (pgx.ErrNoRows) once it is
-- gone, and the caller cancels the task. They deliberately skip
-- lock_task_owner_rows: the Lead Agent swap calls this while holding
-- chat_session and agent FOR UPDATE, and that function's FOR KEY SHARE on the
-- workspace would invert DeleteWorkspace's workspace -> chat_session order and
-- deadlock with it. The swap does not change the task's workspace, so the
-- workspace lock adds nothing here.
UPDATE agent_task_queue
SET agent_id = sqlc.arg('agent_id'),
    runtime_id = sqlc.arg('runtime_id'),
    status = 'queued',
    fire_at = CASE WHEN agent_task_queue.status = 'deferred' THEN now() ELSE agent_task_queue.fire_at END,
    session_id = NULL,
    work_dir = NULL,
    accountable_user_id = sqlc.narg('accountable_user_id'),
    runtime_mcp_overlay = sqlc.arg('runtime_mcp_overlay'),
    runtime_connected_apps = sqlc.arg('runtime_connected_apps'),
    originator_source = sqlc.narg('originator_source'),
    trigger_evidence_kind = sqlc.narg('trigger_evidence_kind'),
    trigger_evidence_ref_id = sqlc.narg('trigger_evidence_ref_id')
WHERE agent_task_queue.id = sqlc.arg('id')
  AND agent_task_queue.status IN ('queued', 'deferred')
  AND EXISTS (SELECT 1 FROM agent a WHERE a.id = sqlc.arg('agent_id') FOR KEY SHARE)
  AND EXISTS (SELECT 1 FROM agent_runtime r WHERE r.id = sqlc.arg('runtime_id') FOR KEY SHARE)
RETURNING *;

-- name: CancelPendingProjectCheckinTasksForSession :many
UPDATE agent_task_queue t
SET status = 'cancelled', completed_at = now(), prepare_lease_expires_at = NULL,
    cancelled_by_type = 'system', cancelled_by_id = NULL, cancelled_by_name = NULL
WHERE t.chat_session_id = $1
  AND t.status IN ('queued', 'dispatched', 'running', 'waiting_local_directory', 'deferred')
  AND (
    t.autopilot_run_id IS NOT NULL
    OR EXISTS (
      SELECT 1 FROM chat_message m
      WHERE m.task_id = t.id
        AND m.role = 'user'
        AND m.message_kind = 'project_checkin'
    )
  )
RETURNING t.*;

-- name: MarkChatFinalizeDeferred :one
-- Arms the deferred chat-finalize marker for a cancelled chat task whose
-- empty-transcript judgment must wait for the daemon's flush ack (#5219).
UPDATE agent_task_queue
SET chat_finalize_deferred_at = now()
WHERE id = $1
RETURNING *;

-- name: ClaimChatFinalizeDeferred :one
-- Atomically claims the deferred marker so the daemon ack and the sweeper
-- cannot both finalize the same task (double-"Stopped." guard).
UPDATE agent_task_queue
SET chat_finalize_deferred_at = NULL
WHERE id = $1 AND chat_finalize_deferred_at IS NOT NULL
RETURNING *;

-- name: ListChatFinalizeDeferredExpired :many
-- Deferred chat finalizations whose grace period elapsed without a daemon
-- ack (dead or partitioned daemon). Batch-capped like the other sweeper
-- queries so one tick can't monopolise the DB.
SELECT * FROM agent_task_queue
WHERE chat_finalize_deferred_at IS NOT NULL
  AND chat_finalize_deferred_at < now() - make_interval(secs => @grace_secs::double precision)
ORDER BY chat_finalize_deferred_at
LIMIT @max_per_tick::int;

-- name: CountRunningTasks :one
-- waiting_local_directory remains capacity-bearing until resume admission has
-- an atomic reservation/CAS gate. Consequently a waiter-only agent is reported
-- idle by RefreshAgentStatusFromTasks but still cannot claim additional work;
-- removing it here alone could exceed max_concurrent_tasks when it resumes.
SELECT count(*) FROM agent_task_queue
WHERE agent_id = $1 AND status IN ('dispatched', 'running', 'waiting_local_directory');

-- name: GetAgentForClaimUpdate :one
SELECT * FROM agent
WHERE id = $1
FOR UPDATE;

-- name: HasTaskForIssue :one
-- Returns true if the issue has any task in any status. Webhook recovery
-- treats even a terminal task as proof that ownership moved downstream.
SELECT EXISTS (SELECT 1 FROM agent_task_queue WHERE issue_id = $1);

-- name: HasActiveTaskForIssue :one
-- Returns true if there is any queued, dispatched, waiting_local_directory,
-- or running task for the issue.
SELECT count(*) > 0 AS has_active FROM agent_task_queue
WHERE issue_id = $1 AND status IN ('queued', 'dispatched', 'running', 'waiting_local_directory');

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

-- name: HasPendingTaskForIssueAndAgent :one
-- Returns true if a specific agent already has a queued or dispatched task
-- for the given issue, or the explicitly-marked deferred task whose channel
-- media must bind before the issue agent runs. Used by @mention trigger dedup.
--
-- head_sha keys the dedup on the commit under review (TEN-356): when a caller
-- passes a non-empty head_sha, a pending task only dedups if it was stamped
-- with the SAME head_sha at enqueue time. If HEAD advanced since the pending
-- task's run began (its context head_sha differs, or predates the stamp and is
-- NULL), the dedup MISSES and a fresh review enqueues against the new HEAD.
-- When head_sha is empty/NULL (issue has no linked PR) the check falls back to
-- the pre-TEN-356 (issue_id, agent_id) key so non-PR issues keep coalescing.
SELECT count(*) > 0 AS has_pending FROM agent_task_queue
WHERE context->>'wakeup_id' IS NULL AND issue_id = $1 AND agent_id = $2
  -- M-359: tier-scoped pending slot — a plain trigger only sees tier-less
  -- rows, an explicit `@agent#tier` trigger only rows stamped with that tier.
  -- COALESCE keeps the zero-arg call path on the exact legacy key.
  AND COALESCE((context->>'requested_tier_id')::uuid, CASE WHEN tier_explicit THEN tier_id END, '00000000-0000-0000-0000-000000000000'::uuid) = COALESCE(sqlc.narg('tier_id')::uuid, '00000000-0000-0000-0000-000000000000'::uuid)
  AND (
    status IN ('queued', 'dispatched')
    OR (status = 'deferred' AND context->>'channel_issue_media_pending' = 'true')
  )
  AND (
    COALESCE(sqlc.narg('head_sha')::text, '') = ''
    OR context->>'head_sha' = sqlc.narg('head_sha')::text
  );

-- name: HasUnstartedTaskForIssueAndAgent :one
-- Returns true when the agent already holds a run for the issue that has not
-- started executing: queued, dispatched, or parked in waiting_local_directory
-- behind a busy local directory (plus the explicitly-marked channel-media
-- deferred task). Status promotion (backlog -> active) uses this to reuse an
-- existing run instead of queueing a second one that would start as soon as the
-- first finishes (#12644). Unlike HasPendingTaskForIssueAndAgent it includes
-- waiting_local_directory, because that run is already claimed and will still
-- execute for this (issue, agent); it keeps the same TEN-356 head_sha keying and
-- ignores wakeup-owned rows.
SELECT count(*) > 0 AS has_unstarted FROM agent_task_queue
WHERE context->>'wakeup_id' IS NULL AND issue_id = $1 AND agent_id = $2
  AND (
    status IN ('queued', 'dispatched', 'waiting_local_directory')
    OR (status = 'deferred' AND context->>'channel_issue_media_pending' = 'true')
  )
  AND (
    COALESCE(sqlc.narg('head_sha')::text, '') = ''
    OR context->>'head_sha' = sqlc.narg('head_sha')::text
  );

-- name: HasPendingTaskForIssueAndAgentInThread :one
-- Same pending/head rules as HasPendingTaskForIssueAndAgent, scoped to one
-- root comment and all descendants. NULL selects assignment-level work.
SELECT count(*) > 0 AS has_pending FROM agent_task_queue
WHERE context->>'wakeup_id' IS NULL AND issue_id = $1 AND agent_id = $2
  -- M-359: tier-scoped pending slot — a plain trigger only sees tier-less
  -- rows, an explicit `@agent#tier` trigger only rows stamped with that tier.
  -- COALESCE keeps the zero-arg call path on the exact legacy key.
  AND COALESCE((context->>'requested_tier_id')::uuid, CASE WHEN tier_explicit THEN tier_id END, '00000000-0000-0000-0000-000000000000'::uuid) = COALESCE(sqlc.narg('tier_id')::uuid, '00000000-0000-0000-0000-000000000000'::uuid)
  AND (
    status IN ('queued', 'dispatched')
    OR (status = 'deferred' AND context->>'channel_issue_media_pending' = 'true')
  )
  AND (
    COALESCE(sqlc.narg('head_sha')::text, '') = ''
    OR context->>'head_sha' = sqlc.narg('head_sha')::text
  )
  AND comment_thread_id IS NOT DISTINCT FROM comment_thread_root_id(sqlc.narg('thread_comment_id')::uuid);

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

-- name: HasPendingTaskForIssueAndAgentExcludingTriggerCommentInThread :one
-- Thread-scoped edit preview: ignore the comment whose old run save replaces.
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
  )
  AND comment_thread_id IS NOT DISTINCT FROM comment_thread_root_id(sqlc.narg('thread_comment_id')::uuid);

-- name: MergeCommentIntoPendingTask :one
-- MUL-4195: fold a newly-arrived comment into an existing task for (issue,
-- agent) that has NOT yet been claimed, instead of letting the
-- HasPendingTaskForIssueAndAgent dedup silently DROP it. The task's prior
-- trigger_comment_id becomes a coalesced ("also cover") comment and
-- @new_trigger_comment_id becomes the new trigger, so the injected prompt shows
-- the latest deliberate instruction while the single run is still told to
-- address every folded comment.
--
-- Target is restricted to a pre-claim task on purpose (MUL-4195 review rounds
-- 2–4). This merge is reached when HasPendingTaskForIssueAndAgent matched a
-- 'queued'/'dispatched' task, or the channel-media deferred task described
-- below. 'dispatched' is deliberately NOT a
-- target: a dispatched / waiting_local_directory / running task has already had
-- its claim response built. Folding afterward would add a planned id that is
-- absent from that response's delivered_comment_ids receipt; completion
-- reconciliation handles it instead. Ordinary 'deferred' rows remain excluded:
-- assignee-fallback escalations have their own fire_at lifecycle and may coexist
-- with a queued primary. The one exception is a task explicitly marked
-- channel_issue_media_pending. It is the issue's sole assigned-agent task and
-- has not been claimable yet, so a new comment must merge into it instead of
-- creating a competing queued task. coalesced_comment_ids remains the pre-claim
-- plan; the claim path records the actual embedded subset in
-- delivered_comment_ids.
--
-- Recompute-on-merge (MUL-4195 review must-fix #1): originator_user_id,
-- runtime_mcp_overlay and runtime_connected_apps are re-stamped to the NEW
-- trigger comment's originator (computed by the caller). Earlier this only
-- repointed the trigger and kept the old originator's overlay/attribution, so a
-- run answering user B's comment could execute under user A's connected-app
-- capabilities and audit identity. Re-stamping means the single coalescing run
-- carries the latest deliberate instruction's originator and the matching
-- overlay — no cross-user capability bleed, no stale attribution. This also
-- removes the previous originator gate + fresh-enqueue fallback, which could not
-- create a second task anyway (the idx_one_pending_task_per_issue_agent unique
-- index allows only one queued/dispatched task per (issue, agent)) and therefore
-- silently dropped the mismatched-originator comment.
--
-- Returns pgx.ErrNoRows when no queued task exists (it was claimed/started
-- between the dedup check and this call, or the only task is already
-- dispatched/running). The caller must NOT blindly enqueue a fresh task in that
-- case — a dispatched sibling would trip the unique index — it defers to
-- completion reconciliation unless no active task exists at all.
UPDATE agent_task_queue
SET coalesced_comment_ids = (
        SELECT COALESCE(array_agg(DISTINCT e), '{}')
        FROM unnest(array_append(coalesced_comment_ids, trigger_comment_id)) AS e
        WHERE e IS NOT NULL AND e <> @new_trigger_comment_id::uuid
    ),
    is_leader_task = CASE WHEN sqlc.narg('new_leader_squad_id')::uuid IS NOT NULL
        THEN TRUE ELSE is_leader_task END,
    squad_id = COALESCE(sqlc.narg('new_leader_squad_id')::uuid, squad_id),
    trigger_comment_id = @new_trigger_comment_id::uuid,
    trigger_summary = COALESCE(sqlc.narg('new_trigger_summary'), trigger_summary),
    -- Re-attribution is ATOMIC (MUL-4302): folding a newly-arrived comment moves the
    -- WHOLE attribution snapshot to that comment's human — person columns, source
    -- label, delegation lineage, rule version, and evidence — computed by the caller
    -- as one attribution.Result. Re-stamping only the person columns would leave a
    -- run showing B accountable while still pointing at A's stale source / evidence /
    -- level. accountable comes from the resolved Result (finalizeAttribution already
    -- guaranteed originator ⟹ accountable == originator; the cross-column CHECK backs it).
    originator_user_id = sqlc.narg('new_originator_user_id')::uuid,
    accountable_user_id = sqlc.narg('new_accountable_user_id')::uuid,
    originator_source = sqlc.narg('new_originator_source'),
    delegated_from_task_id = sqlc.narg('new_delegated_from_task_id')::uuid,
    rule_version_id = sqlc.narg('new_rule_version_id')::uuid,
    trigger_evidence_kind = sqlc.narg('new_trigger_evidence_kind'),
    trigger_evidence_ref_id = sqlc.narg('new_trigger_evidence_ref_id')::uuid,
    runtime_mcp_overlay = sqlc.narg('new_runtime_mcp_overlay'),
    runtime_connected_apps = sqlc.narg('new_runtime_connected_apps')
-- The new trigger has no foreign key to lean on (MUL-11572): lock it FOR KEY
-- SHARE, as the key did, and merge nothing once it is gone.
WHERE EXISTS (
    SELECT 1 FROM comment WHERE comment.id = @new_trigger_comment_id::uuid FOR KEY SHARE
)
  AND id = (
    SELECT t.id FROM agent_task_queue t
    WHERE t.context->>'wakeup_id' IS NULL AND t.issue_id = @issue_id
      AND t.agent_id = @agent_id
      -- M-359: never fold across tier slots — a plain trigger folds into a tier-less row, an explicit `@agent#tier` trigger into its own tier row. Cross-tier siblings are separate runs.
      AND COALESCE((t.context->>'requested_tier_id')::uuid, CASE WHEN t.tier_explicit THEN t.tier_id END, '00000000-0000-0000-0000-000000000000'::uuid) = COALESCE(sqlc.narg('tier_id')::uuid, '00000000-0000-0000-0000-000000000000'::uuid)
      -- An unclaimed generic turn can become a leader turn. Never overwrite
      -- a worker obligation or a different squad's leader context.
      AND (
          sqlc.narg('new_leader_squad_id')::uuid IS NULL
          OR (t.is_leader_task AND t.squad_id = sqlc.narg('new_leader_squad_id')::uuid)
          OR (NOT t.is_leader_task AND t.squad_id IS NULL)
      )
      AND t.comment_thread_id IS NOT DISTINCT FROM comment_thread_root_id(@new_trigger_comment_id::uuid)
      AND (
          t.status = 'queued'
          OR (t.status = 'deferred' AND t.context->>'channel_issue_media_pending' = 'true')
      )
      -- Head-scoped (TEN-356, #5914): never fold across HEADs. The physical
      -- unique index is per (issue_id, agent_id, thread), so an insert-race loser can
      -- collide with a pending task stamped for a DIFFERENT head_sha; merging
      -- into it would give a new-HEAD comment old-HEAD review coverage. Empty/
      -- absent head_sha (no linked PR) matches any task, preserving coalescing.
      AND (
          COALESCE(sqlc.narg('head_sha')::text, '') = ''
          OR t.context->>'head_sha' = sqlc.narg('head_sha')::text
      )
    ORDER BY t.created_at DESC
    LIMIT 1
    FOR UPDATE OF t
)
RETURNING *;

-- name: RegisterPlannedCommentForActiveTask :one
-- #5914: durably register a comment that lost an enqueue race as a PLANNED
-- (undelivered) input on the same-(issue, agent) ACTIVE task whose queued row
-- MergeCommentIntoPendingTask could no longer target (it was claimed →
-- dispatched/running). The losing comment can predate that task's created_at,
-- so completion reconciliation's `created_at > since` window cannot see it;
-- appending it to coalesced_comment_ids (the planned set) WITHOUT touching
-- delivered_comment_ids makes reconcileCommentsOnCompletion replay it as a
-- single bounded follow-up (planned-but-not-delivered ⇒ follow-up).
--
-- Head-scoped (TEN-356): only a task stamped with the SAME head_sha is a target,
-- so a new-HEAD comment is never attached to an old-HEAD run. Returns
-- pgx.ErrNoRows when no same-head active task exists (different HEAD, or the task
-- just terminated) so the caller falls back to the active-task decision.
--
-- 'queued' is DELIBERATELY EXCLUDED (#5914, Elon round 3): a not-yet-claimed
-- task has no claim receipt, so a comment merged into it WILL be recorded as
-- delivered at claim time and never earns a completion follow-up under its own
-- attribution. A queued target must therefore go through the ATOMIC
-- MergeCommentIntoPendingTask (which re-stamps trigger/originator/accountable/
-- overlay), never a bare planned append — otherwise a second member's comment
-- could execute under the first member's identity/connected-apps (MUL-4302).
-- Only claim-receipt statuses (already-built delivered set) are safe planned-id
-- targets.
-- Recheck status on the UPDATE target after a concurrent row-lock wait. The
-- subquery can see an active snapshot while completion commits; appending to
-- that completed row would be too late for its completion replay to see it.
UPDATE agent_task_queue
SET coalesced_comment_ids = (
        SELECT COALESCE(array_agg(DISTINCT e), '{}')
        FROM unnest(array_append(coalesced_comment_ids, @comment_id::uuid)) AS e
        WHERE e IS NOT NULL
    )
WHERE id = (
    SELECT t.id FROM agent_task_queue t
    WHERE t.context->>'wakeup_id' IS NULL AND t.issue_id = @issue_id
      AND t.agent_id = @agent_id
      -- M-359: same tier-slot rule as the merge — planned ids ride the comment\u2019s own tier run, never a sibling tier\u2019s.
      AND COALESCE((t.context->>'requested_tier_id')::uuid, CASE WHEN t.tier_explicit THEN t.tier_id END, '00000000-0000-0000-0000-000000000000'::uuid) = COALESCE(sqlc.narg('tier_id')::uuid, '00000000-0000-0000-0000-000000000000'::uuid)
      AND t.comment_thread_id IS NOT DISTINCT FROM comment_thread_root_id(@comment_id::uuid)
      AND t.status IN ('dispatched', 'running', 'waiting_local_directory')
      AND (
          COALESCE(sqlc.narg('head_sha')::text, '') = ''
          OR t.context->>'head_sha' = sqlc.narg('head_sha')::text
      )
    ORDER BY t.created_at DESC
    LIMIT 1
)
AND status IN ('dispatched', 'running', 'waiting_local_directory')
RETURNING id, coalesced_comment_ids;

-- name: MergeDelegatedFailureCommentIntoPendingTask :one
-- A delegated failure is a platform-owned input, not a new human instruction:
-- fold it into the coordinator's pre-claim task without replacing that task's
-- attribution snapshot. The recovery comment is the newest input, so it becomes
-- the trigger and the prior trigger joins the coalesced plan. This preserves the
-- claim/prompt invariant that trigger_comment_id names the newest comment while
-- retaining the pending task's original human authority and connected apps.
UPDATE agent_task_queue
SET coalesced_comment_ids = (
        SELECT COALESCE(array_agg(DISTINCT e), '{}')
        FROM unnest(array_append(coalesced_comment_ids, trigger_comment_id)) AS e
        WHERE e IS NOT NULL AND e <> @comment_id::uuid
    ),
    trigger_comment_id = @comment_id::uuid,
    trigger_summary = sqlc.narg('trigger_summary')
-- The new trigger has no foreign key to lean on (MUL-11572): lock it FOR KEY
-- SHARE, as the key did, and merge nothing once it is gone.
WHERE EXISTS (SELECT 1 FROM comment WHERE comment.id = @comment_id::uuid FOR KEY SHARE)
  AND id = (
    SELECT t.id FROM agent_task_queue t
    WHERE t.context->>'wakeup_id' IS NULL AND t.issue_id = @issue_id
      AND t.agent_id = @agent_id
      AND t.comment_thread_id IS NOT DISTINCT FROM comment_thread_root_id(@comment_id::uuid)
      AND (
          t.status = 'queued'
          OR (t.status = 'deferred' AND t.context->>'channel_issue_media_pending' = 'true')
      )
      AND t.trigger_comment_id IS DISTINCT FROM @comment_id::uuid
      AND NOT (@comment_id::uuid = ANY(t.coalesced_comment_ids))
    ORDER BY t.created_at DESC
    LIMIT 1
)
RETURNING *;

-- name: HasTaskCoveringDelegatedFailureComment :one
-- Durable idempotency check for a recovery comment. The completion reconciler
-- excludes its own just-completed task when replaying a planned-but-undelivered
-- signal. A planned comment is covered only while its task can still execute;
-- after a task becomes terminal, delivered_comment_ids is the sole durable
-- receipt. This prevents cancelled/failed pre-delivery tasks from swallowing
-- the recovery obligation while still avoiding a loop after real delivery.
SELECT count(*) > 0 AS covered
FROM agent_task_queue
WHERE issue_id = @issue_id
  AND agent_id = @agent_id
  AND (
      @comment_id::uuid = ANY(delivered_comment_ids)
      OR (
          id IS DISTINCT FROM sqlc.narg('exclude_task_id')::uuid
          AND (
              status IN ('queued', 'dispatched', 'running', 'waiting_local_directory')
              OR (status = 'deferred' AND context->>'channel_issue_media_pending' = 'true')
          )
          AND (trigger_comment_id = @comment_id::uuid OR @comment_id::uuid = ANY(coalesced_comment_ids))
      )
  );

-- name: CountDelegatedFailureRecoveryTasks :one
-- Counts dedicated coordinator wakeups for one failed delegated task. Merged
-- recovery signals do not create a new row and therefore do not consume an
-- automatic attempt until they need a standalone successor.
SELECT count(*)
FROM agent_task_queue
WHERE trigger_evidence_kind = 'delegated_failure'
  AND trigger_evidence_ref_id = @failed_task_id;

-- name: GetWorkerFailuresInRecoveryChain :one
-- Counts the earlier failures of one worker on one issue in the automatic
-- recovery chain that led to @source_task_id: failed run -> the recovery run it
-- woke -> the run that recovery dispatched -> and so on. The walk covers other
-- workers' failures too, so a coordinator alternating between two workers is
-- still counted. Any run that is not a dedicated recovery run (a human request,
-- an ordinary worker reply) ends the chain. Each hop is an index lookup,
-- and the depth cap bounds chains left behind by an older server.
WITH RECURSIVE chain AS (
    SELECT prior.agent_id, prior.issue_id, prior.failure_reason, prior.delegated_from_task_id, 1 AS depth
    FROM agent_task_queue recovery
    JOIN agent_task_queue prior ON prior.id = recovery.trigger_evidence_ref_id
    WHERE recovery.id = @source_task_id
      AND recovery.trigger_evidence_kind = 'delegated_failure'
    UNION ALL
    SELECT prior.agent_id, prior.issue_id, prior.failure_reason, prior.delegated_from_task_id, later.depth + 1
    FROM chain later
    JOIN agent_task_queue recovery ON recovery.id = later.delegated_from_task_id
    JOIN agent_task_queue prior ON prior.id = recovery.trigger_evidence_ref_id
    WHERE recovery.trigger_evidence_kind = 'delegated_failure'
      AND later.depth < 50
)
SELECT count(*) AS failures,
       COALESCE(bool_or(chain.failure_reason = ANY(@refusal_reasons::text[])), false)::boolean AS refused
FROM chain
WHERE chain.agent_id = @worker_id::uuid
  AND chain.issue_id IS NOT DISTINCT FROM sqlc.narg('worker_issue_id')::uuid;

-- name: AcknowledgeExhaustedDelegatedFailureRecovery :one
-- Once the bounded automatic attempts are exhausted, record a terminal
-- acknowledgement on the newest recovery task. The outbox treats this receipt
-- as settled, while the service writes a separate visible system comment that
-- tells the user why no further task will be generated.
UPDATE agent_task_queue AS acknowledged
SET delivered_comment_ids = (
    SELECT COALESCE(array_agg(DISTINCT receipt.id), '{}')::uuid[]
    FROM unnest(array_append(acknowledged.delivered_comment_ids, @comment_id::uuid)) AS receipt(id)
)
WHERE acknowledged.id = (
    SELECT attempt.id
    FROM agent_task_queue attempt
    WHERE attempt.trigger_evidence_kind = 'delegated_failure'
      AND attempt.trigger_evidence_ref_id = @failed_task_id
    ORDER BY attempt.created_at DESC, attempt.id DESC
    LIMIT 1
    FOR UPDATE
)
  AND (
      SELECT count(*)
      FROM agent_task_queue attempt_count
      WHERE attempt_count.trigger_evidence_kind = 'delegated_failure'
        AND attempt_count.trigger_evidence_ref_id = @failed_task_id
  ) >= @max_attempts::int
RETURNING acknowledged.*;

-- name: SettleDelegatedFailureRecoveriesForTask :execrows
-- Retire every delegated-failure recovery comment this task actually received.
--
-- Callers MUST run this inside the same transaction that makes the task
-- terminal, and only there. While a task is still dispatched its receipt is
-- REPLACED rather than appended (SetTaskDeliveredCommentIDs), because a reclaim
-- by a differently-capable daemon must be able to drop an id it will not
-- deliver. Settling at receipt-write time would freeze that legitimate
-- transient window into a permanently lost recovery. Once the task is terminal
-- the receipt is final, which is exactly the guarantee this marker records.
--
-- A comment that was only planned into the task and never delivered is absent
-- from delivered_comment_ids, so an automatic cancellation correctly leaves it
-- pending for the sweeper to replay.
--
-- The terminal-status predicate is the guarantee itself, not a caller
-- convention. Settling a dispatched or running task's receipt would freeze the
-- reclaim window into a permanently lost recovery, and this marker is
-- monotonic — there is no later pass that could undo it. A caller that passes a
-- non-terminal task therefore updates nothing rather than silently destroying
-- the obligation.
UPDATE comment recovery
SET recovery_settled_at = now()
FROM agent_task_queue task
WHERE task.id = @task_id
  AND task.status IN ('completed', 'failed', 'cancelled')
  AND recovery.id = ANY(task.delivered_comment_ids)
  AND recovery.author_type = 'system'
  AND recovery.type = 'progress_update'
  AND recovery.source_task_id IS NOT NULL
  AND recovery.recovery_settled_at IS NULL;

-- name: SettleDelegatedFailureRecoveryComment :execrows
-- Retire one recovery comment by id, for the terminal outcomes that are not a
-- task reaching a terminal status: exhaustion of the bounded automatic attempts
-- writes its receipt onto an attempt row that may still be running, and the
-- user-visible explanation comment is what closes the obligation. Callers run
-- this in the same transaction that records that outcome.
UPDATE comment
SET recovery_settled_at = now()
WHERE id = @comment_id
  AND author_type = 'system'
  AND type = 'progress_update'
  AND source_task_id IS NOT NULL
  AND recovery_settled_at IS NULL;

-- name: ListPendingDelegatedFailureRecoveries :many
-- Durable outbox scan for platform recovery comments that are not yet owned by
-- an executable task and have no terminal delivery receipt. Starting from the
-- explicit recovery signal avoids retroactively waking unrelated historical
-- delegated failures. A bounded runtime sweeper replays these comments after a
-- transient dispatch error or process restart.
--
-- recovery_settled_at is what keeps this scan from growing with history. Every
-- other exclusion below is reversible — an issue can leave 'done', a cancelled
-- retry can be superseded — so none of them can be frozen into the index
-- predicate. A delivery receipt on a terminal task cannot be taken back, so
-- that one condition is recorded as durable state instead of being re-proven
-- through four joins and two NOT EXISTS subqueries on every tick. The predicate
-- of idx_comment_delegated_failure_unsettled matches the first four conditions,
-- narrowing the scan to unsettled signals. Reversible eligibility must still
-- be checked before LIMIT so paused signals cannot starve executable ones.
SELECT recovery.*
FROM comment recovery
JOIN agent_task_queue failed ON failed.id = recovery.source_task_id
JOIN agent_task_queue source ON source.id = failed.delegated_from_task_id
JOIN issue source_issue ON source_issue.id = source.issue_id
-- A member turn on a direct-handoff squad's own issue recovers to the squad
-- leader, not to the member that handed the work over. Must match
-- squadDirectHandoffLeader, which picks the same target at dispatch.
LEFT JOIN squad direct_squad
  ON NOT source.is_leader_task
 AND failed.issue_id = source_issue.id
 AND source_issue.assignee_type = 'squad'
 AND direct_squad.id = source_issue.assignee_id
 AND direct_squad.workspace_id = source_issue.workspace_id
 AND direct_squad.archived_at IS NULL
 AND direct_squad.handoff_mode = 'direct'
 AND direct_squad.leader_id <> source.agent_id
 AND direct_squad.leader_id <> failed.agent_id
 AND EXISTS (
     SELECT 1
     FROM squad_member direct_member
     WHERE direct_member.squad_id = direct_squad.id
       AND direct_member.member_type = 'agent'
       AND direct_member.member_id = source.agent_id
 )
JOIN agent source_agent ON source_agent.id = COALESCE(direct_squad.leader_id, source.agent_id)
LEFT JOIN issue_status source_status
  ON source_status.workspace_id = source_issue.workspace_id
 AND source_status.key = source_issue.status
WHERE recovery.author_type = 'system'
  AND recovery.type = 'progress_update'
  AND recovery.source_task_id IS NOT NULL
  AND recovery.recovery_settled_at IS NULL
  -- A deleted recovery signal is withdrawn, even when replies keep its row.
  AND recovery.deleted_at IS NULL
  AND recovery.issue_id = source_issue.id
  AND recovery.workspace_id = source_issue.workspace_id
  AND failed.status = 'failed'
  AND failed.delegated_from_task_id IS NOT NULL
  AND failed.autopilot_run_id IS NULL
  AND failed.trigger_evidence_kind IS DISTINCT FROM 'delegated_failure'
  AND source.autopilot_run_id IS NULL
  AND source.issue_id IS NOT NULL
  AND source.agent_id <> failed.agent_id
  AND source_agent.id <> failed.agent_id
  -- Match canDispatchDelegatedFailureRecovery: lifecycle permits recovery only
  -- for open, non-parked work, and toggling parks_agent off must never
  -- retroactively sweep pre-existing signals that were created while parked.
  AND NOT COALESCE(source_status.parks_agent, source_issue.status = 'backlog')
  AND (
      source_status.parks_agent_disabled_at IS NULL
      OR recovery.created_at > source_status.parks_agent_disabled_at
  )
  -- A coordinator waiting in Triage is the entry's proposed owner, not its
  -- owner, so a worker failure must not wake it (MUL-7189 §2.3). Triage is not
  -- a status, so it is a predicate of its own rather than a CASE arm.
  AND source_issue.triage_state IS NULL
  AND CASE
      WHEN source_issue.status IN ('backlog', 'todo') THEN 'unstarted'
      WHEN source_issue.status IN ('in_progress', 'in_review', 'blocked') THEN 'started'
      WHEN source_issue.status = 'done' THEN 'done'
      WHEN source_issue.status = 'cancelled' THEN 'closed'
      ELSE source_status.category
  END IN ('unstarted', 'started')
  AND source_agent.archived_at IS NULL
  AND source_agent.runtime_id IS NOT NULL
  AND source_agent.workspace_id = source_issue.workspace_id
  AND NOT EXISTS (
      SELECT 1
      FROM agent_task_queue retry
      WHERE retry.parent_task_id = failed.id
        AND retry.status <> 'cancelled'
  )
  AND NOT EXISTS (
      SELECT 1
      FROM agent_task_queue covering
      WHERE covering.issue_id = source_issue.id
        AND covering.agent_id = source_agent.id
        AND (
            recovery.id = ANY(covering.delivered_comment_ids)
            OR (
                (
                    covering.status IN ('queued', 'dispatched', 'running', 'waiting_local_directory')
                    OR (
                        covering.status = 'deferred'
                        AND covering.context->>'channel_issue_media_pending' = 'true'
                    )
                )
                AND (
                    covering.trigger_comment_id = recovery.id
                    OR recovery.id = ANY(covering.coalesced_comment_ids)
                )
            )
        )
  )
ORDER BY recovery.created_at ASC, recovery.id ASC
LIMIT @max_per_tick;

-- name: HasActiveTaskForIssueAndAgent :one
-- MUL-4195: true when the (issue, agent) pair has any non-terminal task in a
-- state whose completion will run completion reconciliation — queued,
-- dispatched, running, waiting_local_directory, or the explicitly-marked
-- channel-media deferred state. Used by the comment enqueue
-- path: when a merge into a pre-claim task fails (the task is already
-- dispatched/running, or a mismatched pre-claim task exists), a fresh queued
-- INSERT would collide with idx_one_pending_task_per_issue_agent AND would risk
-- a duplicate run. Instead the caller relies on that active task's completion
-- reconcile to schedule the guaranteed follow-up, and only enqueues fresh when
-- NO active task exists.
SELECT count(*) > 0 AS has_active FROM agent_task_queue
WHERE issue_id = $1 AND agent_id = $2
  -- M-359: same tier slot as the pending check.
  AND COALESCE((context->>'requested_tier_id')::uuid, CASE WHEN tier_explicit THEN tier_id END, '00000000-0000-0000-0000-000000000000'::uuid) = COALESCE(sqlc.narg('tier_id')::uuid, '00000000-0000-0000-0000-000000000000'::uuid)
  AND (
    status IN ('queued', 'dispatched', 'running', 'waiting_local_directory')
    OR (status = 'deferred' AND context->>'channel_issue_media_pending' = 'true')
  );

-- name: HasActiveTaskForIssueAndAgentInThread :one
-- Active execution and pending work in this comment thread only.
SELECT count(*) > 0 AS has_active FROM agent_task_queue
WHERE issue_id = $1 AND agent_id = $2
  -- M-359: same tier slot as the pending check (thread-scoped).
  AND COALESCE((context->>'requested_tier_id')::uuid, CASE WHEN tier_explicit THEN tier_id END, '00000000-0000-0000-0000-000000000000'::uuid) = COALESCE(sqlc.narg('tier_id')::uuid, '00000000-0000-0000-0000-000000000000'::uuid)
  AND (
    status IN ('queued', 'dispatched', 'running', 'waiting_local_directory')
    OR (status = 'deferred' AND context->>'channel_issue_media_pending' = 'true')
  )
  AND comment_thread_id IS NOT DISTINCT FROM comment_thread_root_id(sqlc.narg('thread_comment_id')::uuid);

-- name: GetLatestTaskRoleForIssueAndAgent :one
-- Returns the role markers from the agent's most recent task on this issue.
-- Used by the squad-leader self-trigger guard to tell apart leader tasks,
-- same-squad worker tasks, and generic agent tasks such as direct mentions or
-- thread-parent replies.
SELECT is_leader_task, squad_id FROM agent_task_queue
WHERE issue_id = $1 AND agent_id = $2
ORDER BY created_at DESC
LIMIT 1;

-- name: ListPendingTasksByRuntime :many
SELECT * FROM agent_task_queue
WHERE runtime_id = $1 AND status IN ('queued', 'dispatched')
ORDER BY priority DESC, created_at ASC;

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

-- name: CancelSupersededDeferredRetriesForRuntimes :many
-- Cancels deferred auto-retry rows that a newer active task has already
-- superseded, so one rerun click still means exactly one more run.
--
-- The narrow race: a manual rerun clears the pending slot, a concurrent FailTask
-- commits a deferred retry (runtime_offline / provider_network's final attempt
-- arm fire_at), and the rerun's own enqueue then succeeds because 'deferred' is
-- outside idx_one_pending_task_per_issue_agent_v2. Both rows now exist. Merely
-- refusing to promote the retry is not enough: once the rerun stops occupying the
-- slot the retry promotes and runs a SECOND time, duplicating the agent's
-- comments, side effects and cost with nothing to signal it. That contradicts
-- both "a manual rerun replaces the pending plan" and FailTask's own "a runnable
-- successor already exists, so no retry is needed".
--
-- Scope is deliberately tight:
--   * retry_of_task_id IS NOT NULL — only auto-retry clones, never a fresh run.
--   * channel-media pending rows are excluded for the same reason: that deferred
--     row is the issue's own task waiting on media, not a superseded retry.
--   * issue_id IS NOT NULL — chat / quick-create tasks have no slot semantics.
--
-- 'running' and 'waiting_local_directory' count as superseding: the duplicate
-- fires precisely when the rerun has STARTED, which is when the row would
-- otherwise no longer look blocked.
UPDATE agent_task_queue r
SET status = 'cancelled', completed_at = now(), prepare_lease_expires_at = NULL,
    cancelled_by_type = 'system', cancelled_by_id = NULL, cancelled_by_name = NULL
WHERE r.runtime_id = ANY(@runtime_ids::uuid[])
  AND r.status = 'deferred'
  AND r.issue_id IS NOT NULL
  AND r.retry_of_task_id IS NOT NULL
  AND COALESCE(r.context->>'channel_issue_media_pending', '') <> 'true'
  AND EXISTS (
    SELECT 1 FROM agent_task_queue successor
    WHERE successor.issue_id = r.issue_id
      AND successor.agent_id = r.agent_id
      AND successor.comment_thread_id IS NOT DISTINCT FROM r.comment_thread_id
      AND successor.id <> r.id
      AND successor.status IN ('queued', 'dispatched', 'running', 'waiting_local_directory')
  )
RETURNING *;

-- name: PromoteDueDeferredTasksForRuntime :many
-- Promotion is fenced against the single queued/dispatched slot
-- idx_one_pending_task_per_issue_agent_thread allows per (issue, agent, thread). A deferred
-- row is NOT covered by that index, so it can legitimately coexist with a queued
-- one — a manual rerun enqueued behind a running task, plus the deferred retry
-- that task's failure armed (runtime_offline, provider_network's final attempt).
-- Flipping such a row to 'queued' unconditionally violates the index, and because
-- the claim loop promotes before it claims, that error blocked every claim on the
-- runtime — including the rerun the operator was waiting for.
--
-- Two fences: skip a row whose (issue, agent, thread) slot is already occupied, and
-- promote at most ONE row per (issue, agent, thread) so a single statement cannot collide
-- with itself. A skipped row stays deferred with fire_at in the past and is
-- promoted by a later tick once the slot frees, so nothing is lost — the human's
-- rerun simply goes first. Chat / quick-create rows (issue_id NULL) are outside
-- the index and bypass both fences.
WITH due AS (
    SELECT t.id,
           t.issue_id,
           row_number() OVER (
               PARTITION BY t.issue_id, t.agent_id, t.comment_thread_id
               ORDER BY t.priority DESC, t.created_at ASC, t.id
           ) AS rn
    FROM agent_task_queue t
    WHERE t.runtime_id = @runtime_id
      AND t.status = 'deferred'
      AND t.fire_at <= now()
      AND EXISTS (
        SELECT 1 FROM agent_runtime r
        WHERE r.id = t.runtime_id
          AND r.status = 'online'
      )
      AND NOT EXISTS (
        SELECT 1 FROM agent_task_queue occupant
        WHERE occupant.issue_id = t.issue_id
          AND occupant.agent_id = t.agent_id
          AND occupant.comment_thread_id IS NOT DISTINCT FROM t.comment_thread_id
          AND occupant.id <> t.id
          AND (
            occupant.status IN ('queued', 'dispatched')
            OR (occupant.status = 'deferred' AND occupant.context->>'channel_issue_media_pending' = 'true')
          )
      )
)
UPDATE agent_task_queue
SET status = 'queued', fire_at = now()
WHERE id IN (SELECT id FROM due WHERE issue_id IS NULL OR rn = 1)
RETURNING *;

-- name: ListClaimCandidateAgents :many
-- Agents with queued work on any of the runtimes, in the order a poll should
-- try them: by the first run each could claim right now, in ClaimAgentTask's
-- order. A run its own fences hold back must not lend its age to the agent, or
-- that agent would take the slot for newer work and keep passing another
-- agent's older run. Agents whose queued runs are all held back come last:
-- they still show the runtime has work, so it is not cached as empty.
-- Keep the runtime check and the fences in sync with ClaimAgentTask.
-- The queue is only read through the two LIMIT 1 laterals, one agent and
-- runtime at a time (MUL-12282). Postgres cannot turn a lateral with LIMIT into
-- a join, so neither can become a semi-join that matches the runtime list
-- against every queued run on the server, which an EXISTS here did.
SELECT a.id AS agent_id, r.id AS runtime_id
FROM agent a
JOIN agent_runtime r ON r.id = a.runtime_id
JOIN LATERAL (
    SELECT 1
    FROM agent_task_queue atq
    WHERE atq.agent_id = a.id
      AND atq.runtime_id = r.id
      AND atq.status = 'queued'
      AND (atq.context->>'wakeup_id' IS NULL OR EXISTS (SELECT 1 FROM issue_wakeup w WHERE w.id=(atq.context->>'wakeup_id')::uuid AND w.disabled_at IS NULL AND w.revision=(atq.context->>'wakeup_revision')::bigint))
    LIMIT 1
) queued ON TRUE
LEFT JOIN LATERAL (
    SELECT (COALESCE(atq.fire_at, atq.created_at) AT TIME ZONE 'UTC') - atq.priority * interval '1 hour' AS claim_rank
    FROM agent_task_queue atq
    WHERE atq.agent_id = a.id
      AND atq.runtime_id = r.id
      AND atq.status = 'queued'
      AND r.status = 'online'
      AND (atq.context->>'wakeup_id' IS NULL OR EXISTS (SELECT 1 FROM issue_wakeup w WHERE w.id=(atq.context->>'wakeup_id')::uuid AND w.disabled_at IS NULL AND w.revision=(atq.context->>'wakeup_revision')::bigint))
      AND NOT EXISTS (
          SELECT 1 FROM agent_task_queue checking
          WHERE checking.agent_id = atq.agent_id
            AND checking.runtime_id = atq.runtime_id
            AND checking.failure_reason = 'cleanup_unconfirmed'
            AND checking.status = 'failed'
            AND checking.result->>'process_cleanup_confirmed' IS DISTINCT FROM 'true'
            AND (checking.result->>'process_cleanup_check_until')::timestamptz > now()
            AND NOT EXISTS (
                SELECT 1 FROM agent_task_queue manual
                WHERE manual.agent_id = atq.agent_id
                  AND manual.runtime_id = atq.runtime_id
                  AND manual.rerun_of_task_id IS NOT NULL
                  AND manual.retry_of_task_id IS NULL
                  AND manual.created_at > checking.completed_at
                  AND (manual.id = atq.id OR manual.status = 'completed')
            )
      )
      AND NOT EXISTS (
          SELECT 1 FROM agent_task_queue active
          WHERE active.agent_id = atq.agent_id
            AND active.status IN ('dispatched', 'running', 'waiting_local_directory')
            AND (
              (atq.issue_id IS NOT NULL AND active.issue_id = atq.issue_id)
              OR (atq.chat_session_id IS NOT NULL AND active.chat_session_id = atq.chat_session_id)
              OR (atq.doc_id IS NOT NULL AND active.doc_id = atq.doc_id)
              OR (
                atq.issue_id IS NULL
                AND atq.chat_session_id IS NULL
                AND atq.autopilot_run_id IS NULL
                AND atq.doc_id IS NULL
                AND active.issue_id IS NULL
                AND active.chat_session_id IS NULL
                AND active.autopilot_run_id IS NULL
                AND active.doc_id IS NULL
              )
            )
      )
      AND NOT EXISTS (
          SELECT 1 FROM agent_task_queue ahead
          WHERE ahead.chat_session_id = atq.chat_session_id
            AND ahead.agent_id = atq.agent_id
            AND ahead.runtime_id = atq.runtime_id
            AND ahead.status = 'queued'
            AND (-ahead.priority, ahead.created_at, ahead.id) < (-atq.priority, atq.created_at, atq.id)
      )
    ORDER BY (COALESCE(atq.fire_at, atq.created_at) AT TIME ZONE 'UTC') - atq.priority * interval '1 hour', atq.id
    LIMIT 1
) head ON TRUE
WHERE r.id = ANY(@runtime_ids::uuid[])
  AND r.visibility IN ('public', 'private')
ORDER BY head.claim_rank ASC NULLS LAST, a.id;

-- name: NextDeferredTaskFireAtForRuntimes :one
-- Returns the next future deferred task for a daemon's authorized runtime set,
-- or an eligible task that crossed fire_at during this claim. Overdue tasks
-- whose runtime is offline or that are blocked by an existing issue+agent
-- occupant are omitted so they cannot cause a tight poll loop. Keep both fences
-- in sync with PromoteDueDeferredTasksForRuntimes: a task that cannot be
-- promoted must not advertise an immediate follow-up claim. The response
-- converts the timestamp to a relative delay, avoiding any dependency on
-- daemon/server clock synchronization.
SELECT MIN(fire_at)::timestamptz
FROM agent_task_queue t
WHERE t.runtime_id = ANY(@runtime_ids::uuid[])
  AND t.status = 'deferred'
  AND EXISTS (
    SELECT 1 FROM agent_runtime r
    WHERE r.id = t.runtime_id
      AND r.status = 'online'
  )
  AND (
    t.fire_at > now()
    OR NOT EXISTS (
      SELECT 1 FROM agent_task_queue occupant
      WHERE occupant.issue_id = t.issue_id
        AND occupant.agent_id = t.agent_id
          AND occupant.comment_thread_id IS NOT DISTINCT FROM t.comment_thread_id
        AND occupant.id <> t.id
        AND (
          occupant.status IN ('queued', 'dispatched')
          OR (occupant.status = 'deferred' AND occupant.context->>'channel_issue_media_pending' = 'true')
        )
    )
  );

-- name: PromoteDueDeferredTasksForRuntimes :many
-- Batch variant of PromoteDueDeferredTasksForRuntime (MUL-4257): promotes all
-- due deferred tasks across the runtime set in one UPDATE. Carries the same two
-- fences as the singular query; see its comment for why.
WITH due AS (
    SELECT t.id,
           t.issue_id,
           row_number() OVER (
               PARTITION BY t.issue_id, t.agent_id, t.comment_thread_id
               ORDER BY t.priority DESC, t.created_at ASC, t.id
           ) AS rn
    FROM agent_task_queue t
    WHERE t.runtime_id = ANY(@runtime_ids::uuid[])
      AND t.status = 'deferred'
      AND t.fire_at <= now()
      AND EXISTS (
        SELECT 1 FROM agent_runtime r
        WHERE r.id = t.runtime_id
          AND r.status = 'online'
      )
      AND NOT EXISTS (
        SELECT 1 FROM agent_task_queue occupant
        WHERE occupant.issue_id = t.issue_id
          AND occupant.agent_id = t.agent_id
          AND occupant.comment_thread_id IS NOT DISTINCT FROM t.comment_thread_id
          AND occupant.id <> t.id
          AND (
            occupant.status IN ('queued', 'dispatched')
            OR (occupant.status = 'deferred' AND occupant.context->>'channel_issue_media_pending' = 'true')
          )
      )
)
UPDATE agent_task_queue
SET status = 'queued', fire_at = now()
WHERE id IN (SELECT id FROM due WHERE issue_id IS NULL OR rn = 1)
RETURNING *;

-- name: ListActiveTasksByIssue :many
-- Backs the issue-detail "agent live" banner. Includes 'queued' so the
-- banner shows up the moment a task is enqueued — not only after a runtime
-- claims it. The queued window can be long when the runtime is offline or
-- busy on a prior task, and a silent UI during that window looks like the
-- platform never received the trigger.
SELECT * FROM agent_task_queue
WHERE issue_id = $1 AND status IN ('queued', 'dispatched', 'running', 'waiting_local_directory')
ORDER BY created_at DESC;

-- name: ListActiveTasksByIssueFamily :many
-- Cross-issue coordination read for parallel sub-issue work (#7768). Given a
-- family root — the target issue's parent, or the target itself when it has
-- none — return every in-flight task on the root and on all of its children,
-- so a run can see who else is already working in the family before it starts
-- overlapping work. Advisory only: nothing here gates, queues, or serialises
-- anything.
--
-- Same active set as ListActiveTasksByIssue, including 'queued': a queued
-- sibling cannot answer you yet, but it is about to touch the same code, which
-- is exactly what the caller is trying to find out. The status column tells the
-- two apart.
--
-- Issue identity is joined in because the caller renders runs from several
-- issues in one list and cannot label a row from the task alone. agent_id is
-- here for the same reason: this read spans agents, and which one is on a
-- sibling is the answer, not a detail.
--
-- Columns are named rather than embedded. This is the coordination question,
-- not the execution log: result and context are JSONB blobs, and work_dir /
-- trigger_summary / the attribution ids are all execution-log fields that a
-- caller asking "who else is here?" never reads. Selecting them would make
-- Postgres detoast and ship roughly 5x the bytes per row for nothing.
--
-- Ordered running-first so the truncation the LIMIT may impose drops the least
-- interesting rows, and bounded because a parent with hundreds of children must
-- not turn one coordination read into an unbounded scan.
SELECT
    atq.id AS task_id,
    atq.agent_id,
    atq.issue_id,
    atq.status,
    atq.created_at,
    atq.started_at,
    w.issue_prefix,
    i.number AS issue_number,
    i.title AS issue_title
FROM agent_task_queue atq
JOIN issue i ON i.id = atq.issue_id
JOIN workspace w ON w.id = i.workspace_id
WHERE i.workspace_id = @workspace_id
  AND (i.id = @root_issue_id::uuid OR i.parent_issue_id = @root_issue_id::uuid)
  AND atq.status IN ('queued', 'dispatched', 'running', 'waiting_local_directory')
ORDER BY
    CASE atq.status
        WHEN 'running' THEN 0
        WHEN 'dispatched' THEN 1
        WHEN 'waiting_local_directory' THEN 2
        ELSE 3
    END,
    atq.created_at DESC
LIMIT @row_limit;

-- name: GetWorkspaceAgentRunCounts :many
-- Total task runs per agent over the trailing 30 days, used by the Agents
-- list RUNS column. 30-day window keeps the count meaningful (a long-dormant
-- agent shouldn't show "5,420 runs from 2 years ago") and keeps the scan
-- bounded as the workspace ages.
-- Counts the same rows the agent's run history lists (ListAgentTasks): the
-- visibility predicate is copied verbatim so the planner can prove
-- idx_agent_task_queue_history_page applies and count each agent's window
-- from that index alone, instead of reading the agent's whole task history
-- from the heap to filter on created_at.
SELECT
    atq.agent_id,
    COUNT(*)::int AS run_count
FROM agent_task_queue atq
JOIN agent a ON a.id = atq.agent_id
WHERE a.workspace_id = $1
  AND NOT (atq.escalation_for_task_id IS NOT NULL AND atq.started_at IS NULL
           AND atq.status IN ('deferred', 'cancelled'))
  AND atq.created_at > now() - INTERVAL '30 days'
GROUP BY atq.agent_id;

-- name: GetWorkspaceAgentActivity30d :many
-- Returns per-agent daily activity buckets for the last 30 days. Single
-- workspace-wide read backs both surfaces:
--   - Agents list ACTIVITY column — uses only the trailing 7 buckets
--   - Agent detail "Last 30 days" panel — uses the full 30
-- 30 days contains 7 days, so one fetch + a client-side .slice(-7) wins
-- over fetching twice. Days with no completion produce no row; the
-- front-end zero-fills.
--
-- Anchored on completed_at (not created_at) because the sparkline answers
-- "what did this agent produce?" not "what was queued at it?". A task that's
-- still in flight has no completed_at and contributes nothing here — that's
-- correct: in-flight tasks are surfaced via the live presence indicator,
-- not the historical trend.
-- Keep total activity separate from outcomes: cancelled runs belong in the
-- history, but success rate is completed / (completed + failed).
-- idx_agent_task_queue_agent_completed_activity covers every column read
-- here; keep its INCLUDE list in step when this query reads another column.
SELECT
    atq.agent_id,
    DATE_TRUNC('day', atq.completed_at)::timestamptz AS bucket,
    COUNT(*)::int AS task_count,
    COUNT(*) FILTER (WHERE atq.status = 'failed')::int AS failed_count,
    COUNT(*) FILTER (WHERE atq.status = 'completed')::int AS completed_count,
    COUNT(*) FILTER (WHERE atq.status = 'cancelled')::int AS cancelled_count,
    COALESCE(SUM(EXTRACT(EPOCH FROM (atq.completed_at - atq.started_at)) * 1000)
        FILTER (WHERE atq.completed_at > atq.started_at), 0)::float8 AS duration_ms,
    COUNT(*) FILTER (WHERE atq.completed_at > atq.started_at)::int AS duration_count
FROM agent_task_queue atq
JOIN agent a ON a.id = atq.agent_id
WHERE a.workspace_id = $1
  AND atq.completed_at IS NOT NULL
  AND atq.completed_at > now() - INTERVAL '30 days'
GROUP BY atq.agent_id, bucket
ORDER BY atq.agent_id, bucket;

-- name: ListWorkspaceAgentTaskSnapshot :many
-- Returns the tasks the front-end reads off one workspace-wide snapshot:
--   - All active tasks (queued / dispatched / running / waiting_local_directory)
--     — the current workload: working signal + counts (see derive-presence.ts).
--   - Each agent's most recent OUTCOME task (completed / failed) — NOT part of
--     presence since #1823; it is the "last activity" line the Squad hover card
--     renders (agent-live-peek-card.tsx). Kept in this response because shipped
--     desktop builds read it from here; see MUL-5436 for the plan to move it to
--     a dedicated lazy endpoint.
--
-- Cancelled tasks are excluded from the outcome half on purpose: cancel is a
-- procedural signal ("attempt aborted"), not an outcome. It tells us nothing
-- about whether the agent works, so it must NOT be allowed to mask a prior
-- failure. Concretely: if an agent fails and then the user cancels the queued
-- retry (or the parent issue closes and cascades cancels), the failure stays
-- the agent's last real outcome.
--
-- The outcome half is a per-agent LATERAL Top-1 rather than a workspace-wide
-- DISTINCT ON: with idx_agent_task_queue_agent_terminal_latest (migration 233)
-- each agent costs one ordered index scan + LIMIT 1, so the cost no longer
-- grows with how much terminal history the workspace has accumulated. The
-- (created_at, id) tie-break makes the pick deterministic when completed_at
-- ties or is NULL — plain completed_at DESC returned an arbitrary row there.
-- Deferred wakeup retries also remain visible as queued work.
--
-- The active and deferred-wakeup rows are separate UNION ALL branches, not one
-- OR. With the OR, the planner cannot use agent_id as the index condition per
-- workspace agent; it instead builds a BitmapOr over every active row (a scan
-- of the whole idx_agent_task_queue_agent, where status is not the leading
-- column) and every deferred row in the database, then hash-joins the result to
-- this workspace's agents. That made each call cost grow with the whole table,
-- not the workspace. As separate branches, each one is an
-- (agent_id, status) index lookup per workspace agent. The status sets are
-- disjoint, so UNION ALL cannot duplicate a row.
--
-- Every branch JOINs / scans agent because agent_task_queue has no workspace_id.
SELECT atq.* FROM agent_task_queue atq
JOIN agent a ON a.id = atq.agent_id
WHERE a.workspace_id = $1
  AND atq.status IN ('queued', 'dispatched', 'running', 'waiting_local_directory')

UNION ALL

SELECT atq.* FROM agent_task_queue atq
JOIN agent a ON a.id = atq.agent_id
WHERE a.workspace_id = $1
  AND atq.status = 'deferred'
  AND atq.context->>'wakeup_id' IS NOT NULL

UNION ALL

SELECT latest.* FROM agent a
JOIN LATERAL (
  SELECT atq.*
  FROM agent_task_queue atq
  WHERE atq.agent_id = a.id
    AND atq.status IN ('completed', 'failed')
  ORDER BY atq.completed_at DESC NULLS LAST, atq.created_at DESC, atq.id DESC
  LIMIT 1
) latest ON TRUE
WHERE a.workspace_id = $1;

-- name: ListWorkspaceWorkingAgents :many
-- Workspace-level source for consumers that show currently working agents.
-- One row per visible, user-authored agent with at least one task that has
-- actually started running. work_type is optional (empty = every source);
-- source-specific reads use the same precedence as computeTaskKind:
-- chat > autopilot > issue. "issue" intentionally groups direct and
-- comment-triggered issue work. Quick-create work is present only in the
-- unfiltered projection because it has no source FK yet. mine_relation is
-- optional (empty = workspace); when set it narrows issue work to the
-- authenticated member's My Issues relation. parent_issue_id is optional
-- (NULL = workspace); when set it narrows issue work to the direct children
-- of that issue, so an issue detail's sub-issue header reads the same
-- projection as the Issues list header instead of deriving its own count.
-- project_id is optional (NULL = workspace); when set it narrows issue work to
-- that project's issues, for the project page's working-agents section.
SELECT
  a.id,
  a.name,
  a.avatar_url,
  COUNT(*)::int AS running_task_count,
  COALESCE(
    ARRAY_AGG(DISTINCT atq.issue_id ORDER BY atq.issue_id)
      FILTER (WHERE atq.issue_id IS NOT NULL),
    ARRAY[]::uuid[]
  )::uuid[] AS issue_ids
FROM agent a
JOIN agent_task_queue atq ON atq.agent_id = a.id
WHERE a.workspace_id = $1
  AND a.kind = 'user'
  AND a.archived_at IS NULL
  AND atq.status = 'running'
  AND (
    @work_type::text = ''
    OR (@work_type::text = 'chat' AND atq.chat_session_id IS NOT NULL)
    OR (
      @work_type::text = 'autopilot'
      AND atq.chat_session_id IS NULL
      AND atq.autopilot_run_id IS NOT NULL
    )
    OR (
      @work_type::text = 'issue'
      AND atq.chat_session_id IS NULL
      AND atq.autopilot_run_id IS NULL
      AND atq.issue_id IS NOT NULL
    )
  )
  AND (
    @mine_relation::text = ''
    OR EXISTS (
      SELECT 1
      FROM issue i
      WHERE i.id = atq.issue_id
        AND i.workspace_id = a.workspace_id
        AND (
          (
            @mine_relation::text IN ('assigned', 'any')
            AND i.assignee_type = 'member'
            AND i.assignee_id = @member_id::uuid
          )
          OR (
            @mine_relation::text IN ('created', 'any')
            AND ((i.creator_type = 'member' AND i.creator_id = @member_id::uuid)
                 OR i.requester_user_id = @member_id::uuid)
          )
          OR (
            @mine_relation::text IN ('involved', 'any')
            AND (
              (
                i.assignee_type = 'agent'
                AND EXISTS (
                  SELECT 1
                  FROM agent owned_agent
                  WHERE owned_agent.id = i.assignee_id
                    AND owned_agent.workspace_id = a.workspace_id
                    AND owned_agent.owner_id = @member_id::uuid
                )
              )
              OR (
                i.assignee_type = 'squad'
                AND EXISTS (
                  SELECT 1
                  FROM squad s
                  JOIN agent leader ON leader.id = s.leader_id
                  WHERE s.id = i.assignee_id
                    AND s.workspace_id = a.workspace_id
                    AND leader.workspace_id = a.workspace_id
                    AND leader.owner_id = @member_id::uuid
                )
              )
            )
          )
        )
    )
  )
  AND (
    @parent_issue_id::uuid IS NULL
    OR EXISTS (
      SELECT 1
      FROM issue child
      WHERE child.id = atq.issue_id
        AND child.workspace_id = a.workspace_id
        AND child.parent_issue_id = @parent_issue_id::uuid
    )
  )
  AND (
    sqlc.narg('project_id')::uuid IS NULL
    OR EXISTS (
      SELECT 1
      FROM issue pi
      WHERE pi.id = atq.issue_id
        AND pi.workspace_id = a.workspace_id
        AND pi.project_id = sqlc.narg('project_id')::uuid
    )
  )
GROUP BY a.id, a.name, a.avatar_url, a.created_at
ORDER BY a.created_at ASC;

-- name: ListTasksByIssue :many
SELECT * FROM agent_task_queue
WHERE issue_id = $1
ORDER BY created_at DESC;

-- name: ListTasksByIssueSubtree :many
-- UNION deduplicates IDs, so even a corrupt parent cycle terminates.
-- Constrain every recursive step to the authorized root's workspace.
WITH RECURSIVE subtree(id) AS (
    SELECT root.id FROM issue root
    WHERE root.id = sqlc.arg(root_issue_id) AND root.workspace_id = sqlc.arg(workspace_id)
    UNION
    SELECT child.id FROM issue child
    JOIN subtree parent ON child.parent_issue_id = parent.id
    WHERE child.workspace_id = sqlc.arg(workspace_id)
)
SELECT sqlc.embed(atq), i.title AS issue_title, i.number AS issue_number, w.issue_prefix
FROM agent_task_queue atq
JOIN subtree ON subtree.id = atq.issue_id
JOIN issue i ON i.id = atq.issue_id
JOIN workspace w ON w.id = i.workspace_id
WHERE NOT sqlc.arg(active_only)::boolean
   OR atq.status IN ('queued', 'dispatched', 'waiting_local_directory', 'running')
ORDER BY atq.created_at DESC, atq.id;

-- name: ListIssueTimelineTasks :many
-- The timeline only displays result.comment. Leave provider output and
-- handoff notes in the database until the caller opens full run history.
-- UNION deduplicates IDs, so even a corrupt parent cycle terminates.
-- Constrain every recursive step to the authorized root's workspace.
WITH RECURSIVE subtree(id) AS (
    SELECT root.id FROM issue root
    WHERE root.id = sqlc.arg(root_issue_id) AND root.workspace_id = sqlc.arg(workspace_id)
    UNION
    SELECT child.id FROM issue child
    JOIN subtree parent ON child.parent_issue_id = parent.id
    WHERE child.workspace_id = sqlc.arg(workspace_id) AND @include_descendants::boolean
)
SELECT atq.id, atq.agent_id, atq.issue_id, atq.status, atq.priority,
       atq.dispatched_at, atq.started_at, atq.completed_at,
       CASE WHEN jsonb_typeof(atq.result->'comment') = 'string'
            THEN jsonb_build_object('comment', atq.result->'comment')
       END::jsonb AS result,
       atq.error, atq.created_at, atq.context, atq.runtime_id, atq.work_dir,
       atq.trigger_comment_id, atq.chat_session_id, atq.autopilot_run_id,
       atq.attempt, atq.max_attempts, atq.parent_task_id, atq.failure_reason,
       atq.trigger_summary, atq.is_leader_task, atq.squad_id, atq.escalation_for_task_id,
       atq.originator_user_id, atq.coalesced_comment_ids, atq.delivered_comment_ids,
       atq.originator_source, atq.delegated_from_task_id, atq.retry_of_task_id,
       atq.rerun_of_task_id, atq.rule_version_id, atq.trigger_evidence_kind,
       atq.trigger_evidence_ref_id, atq.accountable_user_id, atq.branch_name,
       atq.durable_work_dir, atq.cancelled_by_type, atq.cancelled_by_id,
       atq.cancelled_by_name, atq.usage_squad_id, atq.doc_id, atq.doc_thread_id,
       atq.doc_comment_id, atq.transcript_purged_at, atq.transcript_purged_by,
       i.title AS issue_title, i.number AS issue_number, w.issue_prefix
FROM agent_task_queue atq
JOIN subtree ON subtree.id = atq.issue_id
JOIN issue i ON i.id = atq.issue_id
JOIN workspace w ON w.id = i.workspace_id
WHERE NOT sqlc.arg(active_only)::boolean
   OR atq.status IN ('queued', 'dispatched', 'waiting_local_directory', 'running')
ORDER BY atq.created_at DESC, atq.id;

-- name: RefreshAgentStatusFromTasks :one
-- Persisted agent.status has no queued/resource-wait bucket. Keep dispatched
-- as working because the daemon is actively preparing that task, but do not
-- let a task parked on a local_directory mutex masquerade as executing work.
-- The status guard makes a correct status a no-op: :one returns no rows, so
-- callers neither rewrite updated_at nor publish a redundant status event.
--
-- S1-A1: 'blocked' maps to idle (deliberately not in the working set) — the
-- daemon interrupted the run and released the slot; the agent may take new
-- work while the parked card awaits its human answer.
WITH desired AS (
    SELECT CASE WHEN EXISTS (
        SELECT 1 FROM agent_task_queue q
        WHERE q.agent_id = $1 AND q.status IN ('dispatched', 'running')
    ) THEN 'working' ELSE 'idle' END AS status
)
UPDATE agent AS a
SET status = desired.status,
    updated_at = now()
FROM desired
WHERE a.id = $1 AND a.status IS DISTINCT FROM desired.status
RETURNING a.*;

-- name: GetAgentBySystemKey :one
-- Resolves a workspace's built-in agent by its stable system_key. This is the
-- identity lookup for system agents: their display name is owner-editable, so
-- nothing server-side may key off it.
--
-- Archived rows are included (an active row wins): an archived Mika still holds
-- the workspace's slot, so callers must see it to refuse a second one rather
-- than insert past it.
SELECT * FROM agent
WHERE workspace_id = $1 AND system_key = $2
ORDER BY (archived_at IS NOT NULL) ASC, created_at ASC, id ASC
LIMIT 1;

-- name: CreateSystemUserAgent :one
-- Creates a product-defined agent that members can still see, chat with, and
-- assign issues to. Deliberately kind='user': kind='system' hides the row from
-- agent lists and assignment surfaces and hard deletes it with its runtime.
-- Every product-owned field is a server constant; instructions stays empty
-- because the system half ships with the binary and is layered in at claim
-- time, leaving this column free for the workspace's own notes.
--
-- CONTRACT: call only while holding the per-workspace mika advisory lock. The
-- one-per-workspace invariant rests on a check inside that lock, not on a
-- unique index — migration 172's index keys on (workspace_id, owner_id,
-- runtime_id, system_key), so two different owners or runtimes are distinct
-- tuples and would both insert.
--
-- Takes the workspace write fence (see LockWorkspaceForDelete).
INSERT INTO agent (
    workspace_id, name, description, avatar_url, runtime_mode, runtime_config,
    runtime_id, model, visibility, permission_mode, max_concurrent_tasks,
    owner_id, instructions, custom_env, custom_args, kind, system_key
)
SELECT
    @workspace_id, @name, @description, @avatar_url, @runtime_mode, '{}'::jsonb,
    @runtime_id, @model, @visibility, @permission_mode, @max_concurrent_tasks,
    @owner_id, '', '{}'::jsonb, '[]'::jsonb, 'user', @system_key
WHERE EXISTS (SELECT 1 FROM workspace WHERE workspace.id = @workspace_id FOR KEY SHARE)
RETURNING *;

-- name: GetCommentThreadRootID :one
SELECT comment_thread_root_id(@comment_id::uuid)::uuid AS id;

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

-- name: LockQueuedIssueTaskForReassign :one
-- Locks an issue-linked task before reassigning it so a concurrent daemon
-- claim cannot launch the source task while we cancel and hand off its work.
SELECT * FROM agent_task_queue
WHERE id = @id::uuid
  AND issue_id = @issue_id::uuid
FOR UPDATE;

-- name: MergeReassignedCommentsIntoQueuedTask :one
-- Folds a reassigned task's comment plan into an existing queued task for the
-- target agent on the same (issue, comment_thread) so the unique pending-slot
-- index is respected without dropping comments. For direct-assign tasks (when
-- new_trigger_comment_id is NULL) it preserves the existing queued task's
-- trigger while still returning it as the coalesced target.
UPDATE agent_task_queue
SET coalesced_comment_ids = CASE
        WHEN sqlc.narg('new_trigger_comment_id')::uuid IS NULL THEN coalesced_comment_ids
        ELSE (
            SELECT COALESCE(array_agg(DISTINCT e), '{}')
            FROM unnest(
                array_cat(
                    array_append(coalesced_comment_ids, trigger_comment_id),
                    COALESCE(sqlc.narg('extra_comment_ids')::uuid[], '{}')
                )
            ) AS e
            WHERE e IS NOT NULL AND e <> sqlc.narg('new_trigger_comment_id')::uuid
        )
    END,
    trigger_comment_id = COALESCE(sqlc.narg('new_trigger_comment_id')::uuid, trigger_comment_id),
    trigger_summary = CASE
        WHEN sqlc.narg('new_trigger_comment_id')::uuid IS NULL THEN trigger_summary
        ELSE COALESCE(sqlc.narg('new_trigger_summary'), trigger_summary)
    END,
    originator_user_id = CASE
        WHEN sqlc.narg('new_trigger_comment_id')::uuid IS NULL THEN originator_user_id
        ELSE sqlc.narg('new_originator_user_id')::uuid
    END,
    accountable_user_id = CASE
        WHEN sqlc.narg('new_trigger_comment_id')::uuid IS NULL THEN accountable_user_id
        ELSE sqlc.narg('new_accountable_user_id')::uuid
    END,
    originator_source = CASE
        WHEN sqlc.narg('new_trigger_comment_id')::uuid IS NULL THEN originator_source
        ELSE sqlc.narg('new_originator_source')
    END,
    delegated_from_task_id = CASE
        WHEN sqlc.narg('new_trigger_comment_id')::uuid IS NULL THEN delegated_from_task_id
        ELSE sqlc.narg('new_delegated_from_task_id')::uuid
    END,
    rule_version_id = CASE
        WHEN sqlc.narg('new_trigger_comment_id')::uuid IS NULL THEN rule_version_id
        ELSE sqlc.narg('new_rule_version_id')::uuid
    END,
    trigger_evidence_kind = CASE
        WHEN sqlc.narg('new_trigger_comment_id')::uuid IS NULL THEN trigger_evidence_kind
        ELSE sqlc.narg('new_trigger_evidence_kind')
    END,
    trigger_evidence_ref_id = CASE
        WHEN sqlc.narg('new_trigger_comment_id')::uuid IS NULL THEN trigger_evidence_ref_id
        ELSE sqlc.narg('new_trigger_evidence_ref_id')::uuid
    END,
    runtime_mcp_overlay = CASE
        WHEN sqlc.narg('new_trigger_comment_id')::uuid IS NULL THEN runtime_mcp_overlay
        ELSE sqlc.narg('new_runtime_mcp_overlay')
    END,
    runtime_connected_apps = CASE
        WHEN sqlc.narg('new_trigger_comment_id')::uuid IS NULL THEN runtime_connected_apps
        ELSE sqlc.narg('new_runtime_connected_apps')
    END
-- The new trigger has no foreign key to lean on (MUL-11572): lock it FOR KEY
-- SHARE, as the key did, and merge nothing once it is gone.
WHERE (sqlc.narg('new_trigger_comment_id')::uuid IS NULL OR EXISTS (
    SELECT 1 FROM comment WHERE comment.id = sqlc.narg('new_trigger_comment_id')::uuid FOR KEY SHARE
))
  AND id = (
    SELECT t.id FROM agent_task_queue t
    WHERE t.context->>'wakeup_id' IS NULL
      AND t.issue_id = @issue_id::uuid
      AND t.agent_id = @agent_id::uuid
      AND t.status = 'queued'
      AND t.comment_thread_id IS NOT DISTINCT FROM comment_thread_root_id(sqlc.narg('new_trigger_comment_id')::uuid)
      AND (
          COALESCE(sqlc.narg('head_sha')::text, '') = ''
          OR t.context->>'head_sha' = sqlc.narg('head_sha')::text
      )
    ORDER BY t.created_at DESC
    LIMIT 1
    FOR UPDATE OF t
)
RETURNING *;

-- name: CancelQueuedIssueTaskForReassign :one
-- Cancels a still-queued task and records task-scoped reassignment provenance
-- in context JSONB so the inline comment timeline hides the superseded slot
-- while Execution Log retains an audit link to the replacement agent/task.
-- As in CancelAgentTaskByUser, acknowledge the source agent's planned
-- revisions so delivery retries cannot requeue the inputs just handed off.
UPDATE agent_task_queue AS task
SET status = 'cancelled',
    completed_at = now(),
    prepare_lease_expires_at = NULL,
    cancelled_by_type = sqlc.arg('cancelled_by_type'),
    cancelled_by_id = sqlc.narg('cancelled_by_id'),
    cancelled_by_name = sqlc.narg('cancelled_by_name'),
    context = COALESCE(context, '{}'::jsonb) || jsonb_build_object(
        'reassigned_cancelled_task_id', id::text,
        'reassigned_to_task_id', sqlc.arg('reassigned_to_task_id')::text,
        'reassigned_to_agent_id', sqlc.arg('reassigned_to_agent_id')::text,
        'cancelled_comment_revisions', COALESCE((
            SELECT jsonb_object_agg(c.id::text, c.revision)
            FROM comment c
            JOIN issue i ON i.id = c.issue_id AND i.workspace_id = c.workspace_id
            WHERE i.id = task.issue_id
              AND (c.id = task.trigger_comment_id OR c.id = ANY(task.coalesced_comment_ids))
        ), '{}'::jsonb)
    )
WHERE id = sqlc.arg('id')::uuid
  AND status = 'queued'
RETURNING *;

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

-- name: SyncQueuedIssueTaskPriority :execrows
-- Issue runs take their priority from the issue when they are enqueued; a
-- later priority edit moves the runs still waiting with it. The value is read
-- from the issue row here, so concurrent edits settle on the latest one. Runs
-- a claim has locked are skipped: they are about to start. Chat runs keep
-- their own priority.
UPDATE agent_task_queue AS atq
SET priority = CASE i.priority
    WHEN 'urgent' THEN 4
    WHEN 'high' THEN 3
    WHEN 'medium' THEN 2
    WHEN 'low' THEN 1
    ELSE 0
END
FROM issue AS i
WHERE i.id = @issue_id
  AND atq.id IN (
    SELECT waiting.id FROM agent_task_queue AS waiting
    WHERE waiting.issue_id = @issue_id
      AND waiting.status IN ('queued', 'deferred')
      AND waiting.chat_session_id IS NULL
    FOR UPDATE SKIP LOCKED
  )
  AND atq.priority IS DISTINCT FROM (CASE i.priority
    WHEN 'urgent' THEN 4
    WHEN 'high' THEN 3
    WHEN 'medium' THEN 2
    WHEN 'low' THEN 1
    ELSE 0
  END);
