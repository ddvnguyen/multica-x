-- M-993 account-level quota circuit breaker.
--
-- The wall is derived from failed task rows rather than stored twice: the
-- newest quota failure on a provider account carries the authoritative resume
-- instant, and the Go layer parses it from the row's own completed_at (never
-- wall-clock read time). Two workspaces whose runtimes map to the same account
-- key therefore share one wall with no cross-workspace cooldown table.

-- name: RecentQuotaWallsForAccount :many
SELECT t.id AS task_id,
       t.completed_at AS failed_at,
       t.created_at AS created_at,
       t.failure_reason AS failure_reason,
       t.error AS error_text
FROM agent_task_queue t
JOIN agent_runtime r ON r.id = t.runtime_id
WHERE r.provider = sqlc.arg('provider')
  AND COALESCE(
        NULLIF(r.metadata->>'quota_account_key', ''),
        CASE WHEN r.owner_id IS NOT NULL THEN r.owner_id::text
             ELSE 'runtime:' || r.id::text END
      ) = sqlc.arg('account_key')
  AND t.status = 'failed'
  AND t.completed_at >= now() - interval '8 days'
  AND (t.failure_reason = sqlc.arg('quota_reason')
       OR t.error ILIKE '%5-hour limit%')
ORDER BY t.completed_at DESC NULLS LAST, t.created_at DESC
LIMIT 32;

-- name: FindQuotaDeferredTaskForIssueAgent :one
-- One durable deferred row per (issue, agent) while a wall is live. A later
-- trigger coalesces into it instead of adding another run that will fire into
-- the same wall (M-993 item 4).
SELECT id, fire_at
FROM agent_task_queue
WHERE issue_id = sqlc.arg('issue_id')
  AND agent_id = sqlc.arg('agent_id')
  AND status = 'deferred'
  AND context->>'quota_wall_deferred' = 'true'
ORDER BY created_at DESC
LIMIT 1;
