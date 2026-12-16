-- M-958: Add is_warm_resume and warm_wait_until columns to agent_task_queue.
-- is_warm_resume: stamped at enqueue when resolver matched a warm resumable session.
-- warm_wait_until: optional deadline for cache-preserving queue waits (cache TTL or park timeout).
ALTER TABLE agent_task_queue ADD COLUMN IF NOT EXISTS is_warm_resume BOOLEAN NOT NULL DEFAULT FALSE;
ALTER TABLE agent_task_queue ADD COLUMN IF NOT EXISTS warm_wait_until TIMESTAMPTZ;
