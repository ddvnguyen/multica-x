-- M-774: Index for efficient task_step_telemetry queries by task and sequence.
-- This index supports the insights endpoint and step telemetry lookups.
CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_task_step_telemetry_task_seq
    ON task_step_telemetry (task_id, seq);