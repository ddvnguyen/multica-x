-- name: LockMMXMachineRuntimeKey :exec
SELECT pg_advisory_xact_lock(
    hashtextextended(
        sqlc.arg('owner_id')::text || ':machine_runtime_limit:' ||
        sqlc.arg('daemon_id')::text || ':' ||
        sqlc.arg('runtime_key')::text,
        0
    )
);

-- name: GetMMXMachineRuntimeTarget :one
SELECT
    r.owner_id,
    r.daemon_id,
    (
        CASE
            WHEN r.profile_id IS NOT NULL
                THEN 'profile:' || COALESCE(rp.source_profile_id, rp.id, r.profile_id)::text
            ELSE 'provider:' || COALESCE(r.provider, '')
        END
    )::text AS runtime_key
FROM agent_runtime r
LEFT JOIN runtime_profile rp ON rp.id = r.profile_id
WHERE r.id = sqlc.arg('runtime_id');

-- name: GetMMXMachineRuntimeLimit :one
SELECT max_concurrent
FROM machine_runtime_limit
WHERE owner_id = sqlc.arg('owner_id')
  AND daemon_id = sqlc.arg('daemon_id')
  AND runtime_key = sqlc.arg('runtime_key');

-- name: UpsertMMXMachineRuntimeLimit :exec
INSERT INTO machine_runtime_limit (owner_id, daemon_id, runtime_key, max_concurrent, updated_at)
VALUES (
    sqlc.arg('owner_id'),
    sqlc.arg('daemon_id'),
    sqlc.arg('runtime_key'),
    sqlc.arg('max_concurrent'),
    now()
)
ON CONFLICT (owner_id, daemon_id, runtime_key)
DO UPDATE SET
    max_concurrent = EXCLUDED.max_concurrent,
    updated_at = now();

-- name: DeleteMMXMachineRuntimeLimit :exec
DELETE FROM machine_runtime_limit
WHERE owner_id = sqlc.arg('owner_id')
  AND daemon_id = sqlc.arg('daemon_id')
  AND runtime_key = sqlc.arg('runtime_key');

-- name: CountMMXActiveTasksByMachineRuntime :one
SELECT count(*)
FROM agent_task_queue active
JOIN agent_runtime r ON r.id = active.runtime_id
LEFT JOIN runtime_profile rp ON rp.id = r.profile_id
WHERE active.status IN ('dispatched', 'running', 'waiting_local_directory')
  AND r.owner_id = sqlc.arg('owner_id')
  AND r.daemon_id = sqlc.arg('daemon_id')
  AND (
      CASE
          WHEN r.profile_id IS NOT NULL
              THEN 'profile:' || COALESCE(rp.source_profile_id, rp.id, r.profile_id)::text
          ELSE 'provider:' || COALESCE(r.provider, '')
      END
  )::text = sqlc.arg('runtime_key')::text;

-- name: CountMMXQueuedTasksByMachineRuntime :one
-- Queued, non-parked rows stamped on any runtime of one machine (owner + daemon +
-- runtime_key), across workspaces and tiered or non-tiered agents. The resolver
-- counts these next to the active rows so a burst of enqueues cannot oversubscribe
-- machine_runtime_limit. NULL exclude_id counts every queued row; a set exclude_id
-- drops that one row (the stale-stamp sweep evaluates a queued row against itself).
SELECT count(*)
FROM agent_task_queue queued
JOIN agent_runtime r ON r.id = queued.runtime_id
LEFT JOIN runtime_profile rp ON rp.id = r.profile_id
WHERE queued.status = 'queued'
  AND NOT queued.tier_parked
  AND (sqlc.narg('exclude_id')::uuid IS NULL OR queued.id <> sqlc.narg('exclude_id')::uuid)
  AND r.owner_id = sqlc.arg('owner_id')
  AND r.daemon_id = sqlc.arg('daemon_id')
  AND (
      CASE
          WHEN r.profile_id IS NOT NULL
              THEN 'profile:' || COALESCE(rp.source_profile_id, rp.id, r.profile_id)::text
          ELSE 'provider:' || COALESCE(r.provider, '')
      END
  )::text = sqlc.arg('runtime_key')::text;

-- name: CountMMXCommittedTasksByDaemon :one
-- Rows that hold, or will take, one of a daemon's execution slots: dispatched
-- and running, plus queued non-parked, across every workspace and runtime the
-- daemon serves. waiting_local_directory rows are left out because the daemon
-- releases the slot while they wait. NULL exclude_id counts every queued row.
SELECT count(*)
FROM agent_task_queue task
JOIN agent_runtime r ON r.id = task.runtime_id
WHERE r.owner_id = sqlc.arg('owner_id')
  AND r.daemon_id = sqlc.arg('daemon_id')
  AND (
      task.status IN ('dispatched', 'running')
      OR (
          task.status = 'queued'
          AND NOT task.tier_parked
          AND (sqlc.narg('exclude_id')::uuid IS NULL OR task.id <> sqlc.narg('exclude_id')::uuid)
      )
  );

-- name: ListMMXMachineRuntimeIDs :many
SELECT r.id
FROM agent_runtime r
LEFT JOIN runtime_profile rp ON rp.id = r.profile_id
WHERE r.owner_id = sqlc.arg('owner_id')
  AND r.daemon_id = sqlc.arg('daemon_id')
  AND (
      CASE
          WHEN r.profile_id IS NOT NULL
              THEN 'profile:' || COALESCE(rp.source_profile_id, rp.id, r.profile_id)::text
          ELSE 'provider:' || COALESCE(r.provider, '')
      END
  )::text = sqlc.arg('runtime_key')::text;

-- name: CountMMXMachineRuntimeWorkspaces :one
SELECT count(DISTINCT r.workspace_id)
FROM agent_runtime r
LEFT JOIN runtime_profile rp ON rp.id = r.profile_id
WHERE r.owner_id = sqlc.arg('owner_id')
  AND r.daemon_id = sqlc.arg('daemon_id')
  AND (
      CASE
          WHEN r.profile_id IS NOT NULL
              THEN 'profile:' || COALESCE(rp.source_profile_id, rp.id, r.profile_id)::text
          ELSE 'provider:' || COALESCE(r.provider, '')
      END
  )::text = sqlc.arg('runtime_key')::text;

-- name: GetMMXMachineCooldownUntil :one
WITH target AS (
    SELECT
        r.owner_id,
        r.daemon_id,
        (
            CASE
                WHEN r.profile_id IS NOT NULL
                    THEN 'profile:' || COALESCE(rp.source_profile_id, rp.id, r.profile_id)::text
                ELSE 'provider:' || COALESCE(r.provider, '')
            END
        )::text AS runtime_key
    FROM agent_runtime r
    LEFT JOIN runtime_profile rp ON rp.id = r.profile_id
    WHERE r.id = sqlc.arg('runtime_id')
)
SELECT max(c.until)::timestamptz AS cooldown_until
FROM (
    SELECT m.cooldown_until AS until
    FROM model_tier_member m
    JOIN agent_runtime r ON r.id = m.runtime_id
    LEFT JOIN runtime_profile rp ON rp.id = r.profile_id
    JOIN target t
      ON t.owner_id = r.owner_id
     AND t.daemon_id = r.daemon_id
     AND (
         CASE
             WHEN r.profile_id IS NOT NULL
                 THEN 'profile:' || COALESCE(rp.source_profile_id, rp.id, r.profile_id)::text
             ELSE 'provider:' || COALESCE(r.provider, '')
         END
     ) = t.runtime_key
    WHERE m.enabled
      AND m.model = sqlc.arg('model')
      AND m.cooldown_until > now()
    UNION ALL
    SELECT mt.cooldown_until AS until
    FROM model_tier mt
    JOIN agent_runtime r ON r.id = mt.runtime_id
    LEFT JOIN runtime_profile rp ON rp.id = r.profile_id
    JOIN target t
      ON t.owner_id = r.owner_id
     AND t.daemon_id = r.daemon_id
     AND (
         CASE
             WHEN r.profile_id IS NOT NULL
                 THEN 'profile:' || COALESCE(rp.source_profile_id, rp.id, r.profile_id)::text
             ELSE 'provider:' || COALESCE(r.provider, '')
         END
     ) = t.runtime_key
    WHERE mt.enabled
      AND mt.model = sqlc.arg('model')
      AND mt.cooldown_until > now()
) c;

-- name: PropagateMMXMachineMemberCooldown :exec
WITH target AS (
    SELECT
        r.owner_id,
        r.daemon_id,
        (
            CASE
                WHEN r.profile_id IS NOT NULL
                    THEN 'profile:' || COALESCE(rp.source_profile_id, rp.id, r.profile_id)::text
                ELSE 'provider:' || COALESCE(r.provider, '')
            END
        )::text AS runtime_key
    FROM agent_runtime r
    LEFT JOIN runtime_profile rp ON rp.id = r.profile_id
    WHERE r.id = sqlc.arg('runtime_id')
)
UPDATE model_tier_member m
SET cooldown_until = GREATEST(m.cooldown_until, sqlc.arg('cooldown_until')::timestamptz),
    updated_at = now()
FROM agent_runtime r
LEFT JOIN runtime_profile rp ON rp.id = r.profile_id
JOIN target t
  ON t.owner_id = r.owner_id
 AND t.daemon_id = r.daemon_id
 AND (
     CASE
         WHEN r.profile_id IS NOT NULL
             THEN 'profile:' || COALESCE(rp.source_profile_id, rp.id, r.profile_id)::text
         ELSE 'provider:' || COALESCE(r.provider, '')
     END
 ) = t.runtime_key
WHERE m.runtime_id = r.id
  AND m.model = sqlc.arg('model')
  AND m.enabled;

-- name: PropagateMMXMachineTierCooldown :exec
WITH target AS (
    SELECT
        r.owner_id,
        r.daemon_id,
        (
            CASE
                WHEN r.profile_id IS NOT NULL
                    THEN 'profile:' || COALESCE(rp.source_profile_id, rp.id, r.profile_id)::text
                ELSE 'provider:' || COALESCE(r.provider, '')
            END
        )::text AS runtime_key
    FROM agent_runtime r
    LEFT JOIN runtime_profile rp ON rp.id = r.profile_id
    WHERE r.id = sqlc.arg('runtime_id')
)
UPDATE model_tier mt
SET cooldown_until = GREATEST(mt.cooldown_until, sqlc.arg('cooldown_until')::timestamptz)
FROM agent_runtime r
LEFT JOIN runtime_profile rp ON rp.id = r.profile_id
JOIN target t
  ON t.owner_id = r.owner_id
 AND t.daemon_id = r.daemon_id
 AND (
     CASE
         WHEN r.profile_id IS NOT NULL
             THEN 'profile:' || COALESCE(rp.source_profile_id, rp.id, r.profile_id)::text
         ELSE 'provider:' || COALESCE(r.provider, '')
     END
 ) = t.runtime_key
WHERE mt.runtime_id = r.id
  AND mt.model = sqlc.arg('model')
  AND mt.enabled;

-- name: ClearMMXMachineMemberCooldowns :exec
WITH target AS (
    SELECT
        r.owner_id,
        r.daemon_id,
        (
            CASE
                WHEN r.profile_id IS NOT NULL
                    THEN 'profile:' || COALESCE(rp.source_profile_id, rp.id, r.profile_id)::text
                ELSE 'provider:' || COALESCE(r.provider, '')
            END
        )::text AS runtime_key
    FROM agent_runtime r
    LEFT JOIN runtime_profile rp ON rp.id = r.profile_id
    WHERE r.id = sqlc.arg('runtime_id')
)
UPDATE model_tier_member m
SET cooldown_until = NULL,
    idle_watchdog_strikes = 0,
    updated_at = now()
FROM agent_runtime r
LEFT JOIN runtime_profile rp ON rp.id = r.profile_id
JOIN target t
  ON t.owner_id = r.owner_id
 AND t.daemon_id = r.daemon_id
 AND (
     CASE
         WHEN r.profile_id IS NOT NULL
             THEN 'profile:' || COALESCE(rp.source_profile_id, rp.id, r.profile_id)::text
         ELSE 'provider:' || COALESCE(r.provider, '')
     END
 ) = t.runtime_key
WHERE m.runtime_id = r.id
  AND m.model = sqlc.arg('model')
  AND (
      sqlc.arg('all_workspaces')::boolean
      OR r.workspace_id = sqlc.arg('workspace_id')::uuid
  );

-- name: ClearMMXMachineTierCooldowns :exec
WITH target AS (
    SELECT
        r.owner_id,
        r.daemon_id,
        (
            CASE
                WHEN r.profile_id IS NOT NULL
                    THEN 'profile:' || COALESCE(rp.source_profile_id, rp.id, r.profile_id)::text
                ELSE 'provider:' || COALESCE(r.provider, '')
            END
        )::text AS runtime_key
    FROM agent_runtime r
    LEFT JOIN runtime_profile rp ON rp.id = r.profile_id
    WHERE r.id = sqlc.arg('runtime_id')
)
UPDATE model_tier mt
SET cooldown_until = NULL,
    updated_at = now()
FROM agent_runtime r
LEFT JOIN runtime_profile rp ON rp.id = r.profile_id
JOIN target t
  ON t.owner_id = r.owner_id
 AND t.daemon_id = r.daemon_id
 AND (
     CASE
         WHEN r.profile_id IS NOT NULL
             THEN 'profile:' || COALESCE(rp.source_profile_id, rp.id, r.profile_id)::text
         ELSE 'provider:' || COALESCE(r.provider, '')
     END
 ) = t.runtime_key
WHERE mt.runtime_id = r.id
  AND mt.model = sqlc.arg('model')
  AND (
      sqlc.arg('all_workspaces')::boolean
      OR r.workspace_id = sqlc.arg('workspace_id')::uuid
  );
