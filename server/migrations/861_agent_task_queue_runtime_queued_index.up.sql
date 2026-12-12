-- Single statement: CREATE INDEX CONCURRENTLY cannot run inside a transaction
-- or share a multi-command migration file.
--
-- Serves CountQueuedTasksByRuntime (M-897): the runtime-cap leg of the
-- enqueue/restamp capacity formula counts queued non-parked rows alongside
-- active runs so a burst spilling across members still respects the host
-- cap. Partial on queued non-parked runtime-stamped rows.
CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_agent_task_queue_runtime_queued
    ON agent_task_queue (runtime_id)
    WHERE runtime_id IS NOT NULL
      AND status = 'queued' AND NOT tier_parked;
