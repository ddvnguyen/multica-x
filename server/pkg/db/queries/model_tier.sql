-- Workspace model tiers (M-350). No FKs per repo rule: related rows are
-- validated and cleaned up in application code.

-- M-481: profile columns auto_pick/quota_kinds/ctx_max_tokens/compact_at_pct.
-- Legacy columns manual_only/quota_kind/is_free/provider/runtime/model/
-- thinking/service_tier/provider_slots/cooldown_until are kept in sync for
-- pre-481 binaries and legacy tasks.
-- name: CreateModelTier :one
INSERT INTO model_tier (
    workspace_id, name, idx, runtime_id, provider, model,
    thinking_level, service_tier, cost, quality, provider_slots, enabled,
    roles, manual_only, quota_kind, is_free,
    auto_pick, quota_kinds, ctx_max_tokens, compact_at_pct,
    custom_args, allow_fallback, context_ceiling_tokens,
    cost_model, cost_config, first_output_timeout_sec,
    source_tier_id
) VALUES (
    $1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12,
    COALESCE(sqlc.narg('roles')::text[], '{}'::text[]),
    COALESCE(sqlc.narg('manual_only')::boolean, FALSE),
    COALESCE(sqlc.narg('quota_kind')::text, 'none'),
    COALESCE(sqlc.narg('is_free')::boolean, TRUE),
    COALESCE(sqlc.narg('auto_pick')::boolean, NOT COALESCE(sqlc.narg('manual_only')::boolean, FALSE)),
    COALESCE(sqlc.narg('quota_kinds')::text[], '{}'::text[]),
    COALESCE(sqlc.narg('ctx_max_tokens')::int, 280000),
    COALESCE(sqlc.narg('compact_at_pct')::int, 75),
    COALESCE(sqlc.narg('custom_args')::jsonb, '[]'::jsonb),
    COALESCE(sqlc.narg('allow_fallback')::boolean, FALSE),
    sqlc.narg('context_ceiling_tokens')::int,
    COALESCE(sqlc.narg('cost_model')::text, 'token_quota'),
    COALESCE(sqlc.narg('cost_config')::jsonb, '{}'::jsonb),
    sqlc.narg('first_output_timeout_sec')::int,
    sqlc.narg('source_tier_id')::uuid
) RETURNING *;

-- name: GetModelTierInWorkspace :one
SELECT * FROM model_tier
WHERE id = $1 AND workspace_id = $2;

-- M-959: unconditional by-id read for server-internal callers that already
-- hold a tier id from a task row (the hour-quota lease touch on task
-- completion). The workspace comes back on the row; callers must not expose
-- it across workspaces.
-- name: GetModelTierByID :one
SELECT * FROM model_tier
WHERE id = $1;

-- name: SetModelTierAutoPick :exec
UPDATE model_tier
SET auto_pick = $2, manual_only = NOT $2, updated_at = now()
WHERE id = $1;

-- M-359: explicit `@agent#tier` lookup. Case-insensitive exact match on the
-- slug-safe name; the idx_model_tier_workspace_name index covers the scan.
-- name: GetModelTierByNameInWorkspace :one
SELECT * FROM model_tier
WHERE workspace_id = $1 AND lower(name) = lower($2);

-- name: ListModelTiers :many
SELECT * FROM model_tier
WHERE workspace_id = $1
ORDER BY idx ASC, created_at ASC;

-- M-838: the timed fallback set for a parked auto task. Only enabled tiers
-- the Owner flagged allow_fallback, in the same idx/creation order the normal
-- resolver uses. The caller checks member capacity; manual_only is not
-- filtered here because this path is the one place it may be used.
-- name: ListFallbackModelTiers :many
SELECT * FROM model_tier
WHERE workspace_id = $1
  AND allow_fallback
  AND enabled
ORDER BY idx ASC, created_at ASC;

-- name: UpdateModelTier :one
UPDATE model_tier
SET name = $2,
    idx = $3,
    runtime_id = $4,
    provider = $5,
    model = $6,
    thinking_level = $7,
    service_tier = $8,
    cost = $9,
    quality = $10,
    provider_slots = $11,
    enabled = $12,
    roles = COALESCE(sqlc.narg('roles')::text[], roles),
    manual_only = COALESCE(sqlc.narg('manual_only')::boolean, manual_only),
    quota_kind = COALESCE(sqlc.narg('quota_kind')::text, quota_kind),
    is_free = COALESCE(sqlc.narg('is_free')::boolean, is_free),
    auto_pick = COALESCE(sqlc.narg('auto_pick')::boolean, auto_pick),
    quota_kinds = COALESCE(sqlc.narg('quota_kinds')::text[], quota_kinds),
    ctx_max_tokens = COALESCE(sqlc.narg('ctx_max_tokens')::int, ctx_max_tokens),
    compact_at_pct = COALESCE(sqlc.narg('compact_at_pct')::int, compact_at_pct),
    context_ceiling_tokens = sqlc.narg('context_ceiling_tokens')::int,
    custom_args = COALESCE(sqlc.narg('custom_args')::jsonb, custom_args),
    allow_fallback = COALESCE(sqlc.narg('allow_fallback')::boolean, allow_fallback),
    cost_model = COALESCE(sqlc.narg('cost_model')::text, cost_model),
    cost_config = COALESCE(sqlc.narg('cost_config')::jsonb, cost_config),
    first_output_timeout_sec = sqlc.narg('first_output_timeout_sec')::int,
    updated_at = now()
WHERE id = $1
RETURNING *;

-- name: DeleteModelTier :exec
DELETE FROM model_tier WHERE id = $1;

-- name: ReorderModelTiers :exec
-- The caller passes the full ordered id list; position in the array becomes
-- the new idx (0 first … 99 last). Rows not in the list keep their idx.
UPDATE model_tier t
SET idx = o.pos,
    updated_at = now()
FROM (SELECT u.id, (u.ord - 1) AS pos
      FROM unnest(@ids::uuid[]) WITH ORDINALITY AS u(id, ord)) o
WHERE t.workspace_id = @workspace_id AND t.id = o.id;

-- Agent tier selection (M-351). The join behind the Agent page "Use tiers"
-- switch: an agent with use_tiers stores its chosen tier ids here. No FKs per
-- repo rule. ListAgentTiers joins model_tier so the resolver walks enabled
-- tiers ordered by idx in one round trip; a tier deleted out from under an
-- agent simply stops appearing (UI shows "unavailable", never silently
-- reassigns). SetAgentTiers replaces the whole selection: delete-then-insert
-- in one statement keeps partial writes impossible without a tx.

-- name: ListAgentTiers :many
SELECT t.* FROM model_tier t
JOIN agent_tier at ON at.tier_id = t.id
WHERE at.agent_id = $1
ORDER BY t.idx ASC, t.created_at ASC;

-- M-423: role-filtered selection for the resolver. One agent role, one pass:
-- an agent with a role set matches only tiers carrying that role; a legacy
-- agent with no role (NULL/empty) keeps its existing selections unfiltered.
-- A role-set agent NEVER matches a tier with empty roles (unconfigured rows
-- stay invisible until an admin assigns them a role).
-- name: ListAgentTiersForRole :many
SELECT t.* FROM model_tier t
JOIN agent_tier at ON at.tier_id = t.id
WHERE at.agent_id = sqlc.arg('agent_id')::uuid
  AND (sqlc.arg('role')::text IS NULL OR sqlc.arg('role')::text = ''
    OR sqlc.arg('role')::text = ANY (t.roles))
ORDER BY t.idx ASC, t.created_at ASC;

-- name: ListAgentTierIDs :many
SELECT tier_id FROM agent_tier
WHERE agent_id = $1;

-- name: SetAgentTiers :execrows
DELETE FROM agent_tier WHERE agent_id = sqlc.arg('agent_id')::uuid;

-- name: AddAgentTier :execrows
INSERT INTO agent_tier (agent_id, tier_id)
VALUES (sqlc.arg('agent_id')::uuid, sqlc.arg('tier_id')::uuid)
ON CONFLICT DO NOTHING;

-- name: ClearAgentTiers :exec
DELETE FROM agent_tier WHERE agent_id = $1;

-- name: DeleteTierAgentSelections :exec
DELETE FROM agent_tier WHERE tier_id = $1;

-- M-352: arms a tier's provider cooldown (NULL clears it). Runtime state, not
-- an edit of the tier, so updated_at is deliberately left alone: the Settings
-- row keeps showing when an admin last changed the tier itself.
-- name: SetModelTierCooldown :exec
UPDATE model_tier SET cooldown_until = $2 WHERE id = $1;

-- M-481: arms a member's cooldown. Cooldown is per member (a 429 on one
-- provider must not block another member of the same tier).
-- name: SetModelTierMemberCooldown :exec
UPDATE model_tier_member SET cooldown_until = $2, updated_at = now() WHERE id = $1;

-- M-772: explicit admin "clear cooldown / re-check now". Clears the legacy
-- tier row and every member of the tier in one action, because a tier's row
-- mirrors its picked member and the Settings row shows a single state.
-- name: ClearModelTierCooldowns :exec
UPDATE model_tier SET cooldown_until = NULL WHERE id = $1;

-- name: ClearModelTierMemberCooldowns :exec
-- M-887: an explicit "clear cooldown / re-check now" also ends the
-- idle_watchdog escalation, so the next silent stop starts again at the base
-- window instead of resuming at the 6h ceiling.
UPDATE model_tier_member
SET cooldown_until = NULL, idle_watchdog_strikes = 0, updated_at = now()
WHERE tier_id = $1;

-- M-351 / M-887: claim-time provider_slots enforcement. A tier-stamped task
-- claimed inside the runtime capacity lock asks whether its tier is over
-- capacity. TRUE means the claim must requeue, not dispatch — two enqueues
-- resolved the same tier before either inserted. The host-wide runtime cap
-- (agent_runtime.max_concurrent_tasks) is enforced separately at claim time,
-- so this query only counts legacy (no member_id) active rows on tier_id.
-- name: TierTaskOverCapacity :one
SELECT EXISTS (
    SELECT 1 FROM model_tier t
    WHERE t.id = (SELECT atq.tier_id FROM agent_task_queue atq WHERE atq.id = $1)
      AND t.enabled
      AND (SELECT atq.tier_member_id FROM agent_task_queue atq WHERE atq.id = $1) IS NULL
      AND (
            SELECT count(*) FROM agent_task_queue active
            WHERE active.tier_id = t.id
              AND active.tier_member_id IS NULL
              AND active.status IN ('dispatched', 'running', 'waiting_local_directory')
              AND active.id <> $1
          ) >= GREATEST(t.provider_slots, 1)
) AS over_capacity;

-- M-481 / M-887: member-aware claim-time capacity. Enforces member
-- provider_slots per tier_member_id (served by partial index
-- idx_agent_task_queue_tier_member_active from migration 856); the host-wide
-- runtime cap is enforced separately via agent_runtime.max_concurrent_tasks.
-- name: TierMemberTaskOverCapacity :one
SELECT EXISTS (
    SELECT 1 FROM model_tier_member m
    WHERE m.id = (SELECT atq.tier_member_id FROM agent_task_queue atq WHERE atq.id = $1)
      AND m.enabled
      AND (
            SELECT count(*) FROM agent_task_queue active
            WHERE active.tier_member_id = m.id
              AND active.tier_member_id IS NOT NULL
              AND active.status IN ('dispatched', 'running', 'waiting_local_directory')
              AND active.id <> $1
          ) >= GREATEST(m.provider_slots, 1)
               -- M-958: warm-session resumes may use the member's extra
               -- resume_concurrency burst slots; fresh tasks may not.
               + CASE
                   WHEN EXISTS (
                       SELECT 1 FROM agent_task_queue atq
                       WHERE atq.id = $1
                         AND atq.is_warm_resume
                         AND (atq.warm_wait_until IS NULL OR atq.warm_wait_until > now())
                   )
                   THEN GREATEST(m.resume_concurrency, 0)
                   ELSE 0
                 END
) AS over_capacity;

-- M-1009: self-excluding queued-count companions for the stale-stamp sweep.
-- MemberFreeSlotsForKind counts a member's committed rows (active + queued),
-- which includes the very queued row being evaluated: on an idle
-- provider_slots=1 member that lone row reads as "full" and the sweep
-- falsely concludes its stamp has no capacity. The *_Excluding variants drop
-- the caller's own row from the queued count (the row being evaluated is
-- queued, so the active count needs no exclusion). Duplicated here rather
-- than added to the runtime.sql counts so every existing caller keeps its
-- exact shape; semantics otherwise mirror CountQueuedTasksBy* there.
-- name: CountQueuedTasksByTierMemberExcluding :one
SELECT count(*) FROM agent_task_queue
WHERE tier_member_id = sqlc.arg('tier_member_id')
  AND status = 'queued' AND NOT tier_parked
  AND id <> sqlc.narg('exclude_id');

-- name: CountQueuedTasksByLegacyTierExcluding :one
SELECT count(*) FROM agent_task_queue
WHERE tier_id = sqlc.arg('tier_id')
  AND tier_member_id IS NULL
  AND status = 'queued' AND NOT tier_parked
  AND id <> sqlc.narg('exclude_id');

-- name: CountQueuedTasksByRuntimeExcluding :one
SELECT count(*) FROM agent_task_queue
WHERE runtime_id = sqlc.arg('runtime_id')
  AND status = 'queued' AND NOT tier_parked
  AND id <> sqlc.narg('exclude_id');
