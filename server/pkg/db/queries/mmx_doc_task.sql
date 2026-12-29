-- Fork-owned doc-discussion enqueue query (M-1230, Tier 3 seam).
-- Mirrors upstream CreateDocCommentTask and adds the tier stamp columns so a
-- runtime-less Role or use_tiers agent can run on the tier-resolved runtime.
-- Kept in its own file so upstream doc_task.sql stays untouched.

-- name: CreateDocCommentTaskWithTier :one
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
      AND lock_task_owner_rows(a.id, NULL, CASE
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
    id, agent_id, runtime_id, issue_id, status, priority, context, trigger_summary,
    doc_id, doc_thread_id, doc_comment_id,
    originator_user_id, accountable_user_id, runtime_mcp_overlay, runtime_connected_apps,
    originator_source, delegated_from_task_id, trigger_evidence_kind, trigger_evidence_ref_id,
    model_override, thinking_level_override, service_tier_override,
    tier_id, tier_member_id, tier_parked, tier_explicit,
    tier_quality_fallback, tier_quality_unverified,
    is_warm_resume, warm_wait_until
)
SELECT
    sqlc.arg(id), sqlc.arg(agent_id), enqueue_agent.runtime_id, NULL, 'queued',
    sqlc.arg(priority), sqlc.arg(context), sqlc.narg(trigger_summary),
    sqlc.arg(doc_id), sqlc.arg(doc_thread_id), sqlc.arg(doc_comment_id),
    sqlc.narg(originator_user_id), sqlc.narg(accountable_user_id),
    sqlc.narg(runtime_mcp_overlay), sqlc.narg(runtime_connected_apps),
    sqlc.narg(originator_source), sqlc.narg(delegated_from_task_id),
    sqlc.narg(trigger_evidence_kind), sqlc.narg(trigger_evidence_ref_id),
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
    sqlc.narg('warm_wait_until')::timestamptz
FROM enqueue_agent
RETURNING *;
