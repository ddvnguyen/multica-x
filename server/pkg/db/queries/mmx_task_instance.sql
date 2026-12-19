-- MMX-owned queries for the generational dsh-runtime instance stamp
-- (M-916 S5). Fork-only file: upstream agent.sql stays untouched.

-- name: StampMMXTaskInstance :exec
-- Records the claiming daemon's ephemeral instance id for a freshly
-- claimed task. Re-claim/reclaim of the same task overwrites the stamp.
INSERT INTO mmx_agent_task_instance (task_id, instance_id, runtime_id)
VALUES (@task_id::uuid, @instance_id::uuid, @runtime_id::uuid)
ON CONFLICT (task_id) DO UPDATE
SET instance_id = EXCLUDED.instance_id,
    runtime_id = EXCLUDED.runtime_id,
    claimed_at = now();

-- name: ListMMXActiveTaskInstances :many
-- Active tasks on a runtime with their claiming instance (NULL instance_id
-- when the task predates the stamp). Used by recover-orphans to spare tasks
-- a still-alive predecessor generation owns.
SELECT atq.id AS task_id,
       m.instance_id AS instance_id
FROM agent_task_queue atq
LEFT JOIN mmx_agent_task_instance m ON m.task_id = atq.id
WHERE atq.runtime_id = @runtime_id::uuid
  AND atq.status IN ('dispatched', 'running', 'waiting_local_directory');

-- name: ListMMXDispatchedTaskInstances :many
-- Dispatched-but-never-started tasks on runtimes with their claiming
-- instance. Used to keep a successor's held_task_ids recovery from
-- redelivering a still-alive predecessor's dispatched tasks.
SELECT atq.id AS task_id,
       m.instance_id AS instance_id
FROM agent_task_queue atq
LEFT JOIN mmx_agent_task_instance m ON m.task_id = atq.id
WHERE atq.runtime_id = ANY(@runtime_ids::uuid[])
  AND atq.status = 'dispatched'
  AND atq.started_at IS NULL;

-- name: FailMMXTasksByID :many
-- Orphan-fails exactly the given tasks. Mirrors the upstream
-- RecoverOrphanedTasksForRuntime UPDATE (same status/reason fields) so the
-- fork recover path settles rows identically; the caller selects the ids.
UPDATE agent_task_queue
SET status = 'failed',
    completed_at = now(),
    error = 'daemon restarted while task was in flight',
    failure_reason = 'runtime_recovery',
    wait_reason = NULL,
    prepare_lease_expires_at = NULL
WHERE id = ANY(@task_ids::uuid[])
  AND status IN ('dispatched', 'running', 'waiting_local_directory')
RETURNING *;

-- name: DeleteMMXTaskInstances :exec
-- Drops stamps for tasks that reached a terminal state via the fork
-- recover path, keeping the fork table bounded to live claims.
DELETE FROM mmx_agent_task_instance
WHERE task_id = ANY(@task_ids::uuid[]);
