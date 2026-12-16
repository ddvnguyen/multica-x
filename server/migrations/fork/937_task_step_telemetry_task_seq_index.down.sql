-- Reverse migration for M-774 index.
DROP INDEX CONCURRENTLY IF EXISTS idx_task_step_telemetry_task_seq;