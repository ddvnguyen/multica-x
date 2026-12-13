-- Single statement: CREATE INDEX CONCURRENTLY cannot run inside a transaction
-- or share a multi-command migration file.
--
-- Serves CountQueuedTasksByLegacyTier (M-897), the pre-M481 companion to
-- migration 859. Partial on queued non-parked rows with only a tier stamp.
CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_agent_task_queue_legacy_tier_queued
    ON agent_task_queue (tier_id)
    WHERE tier_member_id IS NULL
      AND status = 'queued' AND NOT tier_parked;
