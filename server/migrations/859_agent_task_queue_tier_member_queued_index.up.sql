-- Single statement: CREATE INDEX CONCURRENTLY cannot run inside a transaction
-- or share a multi-command migration file.
--
-- Serves CountQueuedTasksByTierMember (M-897): the enqueue/restamp capacity
-- formula counts queued non-parked rows alongside active runs so a wakeup
-- burst spills onto the next free tier instead of over-stamping one member.
-- Partial on queued non-parked member-stamped rows so it only holds backlog.
CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_agent_task_queue_tier_member_queued
    ON agent_task_queue (tier_member_id)
    WHERE tier_member_id IS NOT NULL
      AND status = 'queued' AND NOT tier_parked;
