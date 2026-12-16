-- M-958: Revert warm-resume columns.
ALTER TABLE agent_task_queue DROP COLUMN IF EXISTS warm_wait_until;
ALTER TABLE agent_task_queue DROP COLUMN IF EXISTS is_warm_resume;
