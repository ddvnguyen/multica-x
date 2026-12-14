-- Single statement: CREATE INDEX CONCURRENTLY cannot run inside a transaction
-- or share a multi-command migration file.
--
-- Serves CountActiveTasksByTierMember (M-887), the per-member slot check the
-- tier resolver and the role-route probe run on every resolve. Before M-887
-- capacity counted active tasks per runtime, so two tiers on one runtime
-- starved each other; the fix counts them per stamped member. Partial on the
-- capacity-bearing statuses so it only holds in-flight rows.
CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_agent_task_queue_tier_member_active
    ON agent_task_queue (tier_member_id)
    WHERE tier_member_id IS NOT NULL
      AND status IN ('dispatched', 'running', 'waiting_local_directory');
