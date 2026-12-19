-- M-916 S5a: partial index for recover-orphans query: filters by status IN (...)
-- and checks instance_id against alive set. NULL instance_id rows (legacy) are
-- always orphaned, so the index excludes them for efficiency.
CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_atq_status_agent_instance
ON agent_task_queue (status, agent_id, instance_id)
WHERE instance_id IS NOT NULL;