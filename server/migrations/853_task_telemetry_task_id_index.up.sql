-- M-774 / MUL-148: Index for efficient task_telemetry lookups by task.
CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_task_telemetry_task_id
    ON task_telemetry (task_id);
