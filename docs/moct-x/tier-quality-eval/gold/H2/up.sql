CREATE TABLE agent_task_queue_new (
  id TEXT PRIMARY KEY,
  runtime_id TEXT,
  status TEXT NOT NULL CHECK (status IN ('queued', 'running', 'done', 'parked')),
  tier_id TEXT,
  tier_parked INTEGER NOT NULL DEFAULT 0
);
INSERT INTO agent_task_queue_new (id, runtime_id, status)
  SELECT id, runtime_id, status FROM agent_task_queue;
DROP TABLE agent_task_queue;
ALTER TABLE agent_task_queue_new RENAME TO agent_task_queue;
