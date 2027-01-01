-- Fork-only batch lookup queries for comment mention trigger resolution (Tier 3 seam).
-- Keeping these in a fork-owned file avoids growing the diff against upstream
-- agent.sql / squad.sql / workspace.sql and their generated *.sql.go files.

-- name: GetSquadsInWorkspaceByIDs :many
SELECT * FROM squad
WHERE id = ANY(@ids::uuid[]) AND workspace_id = @workspace_id;

-- name: IsWorkspaceAgentPresetsEnabled :one
-- Lean read of the workspace agent_presets_enabled setting for mention and
-- preset resolution paths without loading the full workspace row.
SELECT COALESCE(settings @> '{"agent_presets_enabled":true}'::jsonb, false)::boolean AS enabled
FROM workspace
WHERE id = $1;

-- name: ListAgentPresetsWithTierByIDs :many
SELECT
    p.id,
    p.agent_id,
    COALESCE(t.name, '')::text AS tier_name
FROM agent_preset p
JOIN model_tier t ON t.id = p.tier_id AND t.workspace_id = p.workspace_id
WHERE p.id = ANY(@ids::uuid[]) AND p.workspace_id = @workspace_id;

-- name: ListAgentPresetAliasesByLegacyAgentIDs :many
SELECT
    p.legacy_agent_id,
    count(*)::bigint AS alias_count,
    min(p.agent_id::text)::uuid AS canonical_agent_id,
    COALESCE(min(t.name), '')::text AS tier_name
FROM agent_preset p
LEFT JOIN model_tier t ON t.id = p.tier_id AND t.workspace_id = p.workspace_id
WHERE p.workspace_id = @workspace_id
  AND p.legacy_agent_id = ANY(@legacy_agent_ids::uuid[])
GROUP BY p.legacy_agent_id;

-- name: GetAgentsInWorkspaceByIDs :many
SELECT * FROM agent
WHERE id = ANY(@ids::uuid[]) AND workspace_id = @workspace_id AND kind = 'user';

-- name: ListPendingTaskAgentTiersForIssueInThread :many
-- Batch equivalent of HasPendingTaskForIssueAndAgentInThread returning all
-- (agent_id, effective_tier_id) pairs with a pending task in the thread.
-- The zero UUID represents a plain (non-tier-explicit) slot.
SELECT DISTINCT
  atq.agent_id,
  COALESCE(
    (atq.context->>'requested_tier_id')::uuid,
    CASE WHEN atq.tier_explicit THEN atq.tier_id END,
    '00000000-0000-0000-0000-000000000000'::uuid
  )::uuid AS effective_tier_id
FROM agent_task_queue atq
JOIN agent a ON a.id = atq.agent_id
WHERE atq.context->>'wakeup_id' IS NULL
  AND a.workspace_id = @workspace_id
  AND atq.issue_id = @issue_id
  AND atq.agent_id = ANY(@agent_ids::uuid[])
  AND (
    atq.status IN ('queued', 'dispatched')
    OR (atq.status = 'deferred' AND atq.context->>'channel_issue_media_pending' = 'true')
  )
  AND (
    COALESCE(sqlc.narg('head_sha')::text, '') = ''
    OR atq.context->>'head_sha' = sqlc.narg('head_sha')::text
  )
  AND atq.comment_thread_id IS NOT DISTINCT FROM comment_thread_root_id(sqlc.narg('thread_comment_id')::uuid);

-- name: ListPendingTaskAgentTiersForIssueExcludingTriggerCommentInThread :many
-- Batch equivalent of HasPendingTaskForIssueAndAgentExcludingTriggerCommentInThread
-- for thread-scoped edit previews.
SELECT DISTINCT
  atq.agent_id,
  COALESCE(
    (atq.context->>'requested_tier_id')::uuid,
    CASE WHEN atq.tier_explicit THEN atq.tier_id END,
    '00000000-0000-0000-0000-000000000000'::uuid
  )::uuid AS effective_tier_id
FROM agent_task_queue atq
JOIN agent a ON a.id = atq.agent_id
WHERE atq.context->>'wakeup_id' IS NULL
  AND a.workspace_id = @workspace_id
  AND atq.issue_id = @issue_id
  AND atq.agent_id = ANY(@agent_ids::uuid[])
  AND (
    atq.status IN ('queued', 'dispatched')
    OR (atq.status = 'deferred' AND atq.context->>'channel_issue_media_pending' = 'true')
  )
  AND atq.trigger_comment_id IS DISTINCT FROM @exclude_trigger_comment_id::uuid
  AND (
    COALESCE(sqlc.narg('head_sha')::text, '') = ''
    OR atq.context->>'head_sha' = sqlc.narg('head_sha')::text
  )
  AND atq.comment_thread_id IS NOT DISTINCT FROM comment_thread_root_id(sqlc.narg('thread_comment_id')::uuid);
