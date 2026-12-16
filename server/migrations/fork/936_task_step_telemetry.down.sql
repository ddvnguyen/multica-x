-- Reverse migration for M-774: task_step_telemetry and original_output_bytes.
DROP TABLE IF EXISTS task_step_telemetry;
ALTER TABLE task_message DROP COLUMN IF EXISTS original_output_bytes;