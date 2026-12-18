-- M-959: the hour_quota 1-hour lease ledger (server/internal/service/tier_cost.go
-- owns the pricing; these queries own the rows). No foreign keys (repo rule).
--
-- A lease is one paid window for (member, model). Only one may be open at a
-- time per (member, model): the resolver opens a new one only when no unexpired
-- lease exists, and a completed task inside a window touches (extends nothing,
-- just records activity) so the window's cost stays amortized across the tasks
-- that used it.

-- name: CreateTierSessionLease :one
INSERT INTO tier_session_lease (
    workspace_id, tier_id, tier_member_id, runtime_id, model, external_session_id,
    started_at, expires_at, credit_cost_usd
)
VALUES (
    sqlc.arg('workspace_id'), sqlc.arg('tier_id'), sqlc.arg('tier_member_id'),
    sqlc.arg('runtime_id'), sqlc.arg('model'), sqlc.narg('external_session_id'),
    sqlc.arg('started_at'), sqlc.arg('expires_at'), sqlc.narg('credit_cost_usd')
)
RETURNING *;

-- name: OpenTierSessionLease :one
-- The single unexpired lease for (member, model), if any. The resolver uses
-- this for the sunk-cost route decision: one open window means the next task
-- on that member/model is marginal-cost zero until it expires.
SELECT *
FROM tier_session_lease
WHERE tier_member_id = sqlc.arg('tier_member_id')
  AND model = sqlc.arg('model')
  AND expires_at > now()
ORDER BY expires_at DESC
LIMIT 1;

-- name: TouchTierSessionLease :exec
-- Record one more task served inside an open window and its wall-clock
-- duration. Never extends the window: the 1-hour credit is fixed when it
-- opened, and extending it would let a member re-open paid time.
UPDATE tier_session_lease
SET task_count = task_count + 1,
    active_seconds = active_seconds + sqlc.arg('active_seconds'),
    updated_at = now()
WHERE id = sqlc.arg('id')
  AND expires_at > now();

-- name: CloseExpiredTierSessionLeases :execrows
-- Housekeeping for expired windows. Kept separate from the live path so a
-- completed task never pays for cleanup on its critical path.
DELETE FROM tier_session_lease
WHERE expires_at <= now();
-- name: DeleteEmptyTierSessionLease :execrows
-- M-1015: drop a window opened at task start when that task failed before any
-- provider session began (429/offline/ghost). Only a window no task has
-- completed into (task_count = 0) that started no earlier than the failed
-- task's own start is removed, so a real session or another task's lease is
-- never touched.
DELETE FROM tier_session_lease
WHERE tier_member_id = sqlc.arg('tier_member_id')
  AND model = sqlc.arg('model')
  AND task_count = 0
  AND started_at >= sqlc.arg('started_at');
