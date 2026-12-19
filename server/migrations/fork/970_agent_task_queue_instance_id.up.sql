-- M-916 S5a: ephemeral per-process daemon instance that claimed the task.
-- Generational blue-green (<gen+1> registering on the shared runtime while
-- <gen> still runs) passes the still-alive instance ids to recover-orphans
-- so it never fails tasks a live predecessor is still executing. NULL on
-- rows claimed before this column or by daemons that do not stamp it.
ALTER TABLE agent_task_queue ADD COLUMN IF NOT EXISTS instance_id UUID;
