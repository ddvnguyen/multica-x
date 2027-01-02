UPDATE agent_task_queue SET status = 'queued' WHERE status = 'parked';
CREATE TABLE agent_task_queue_old (
  id TEXT PRIMARY KEY,
  runtime_id TEXT,
  status TEXT NOT NULL CHECK (status IN ('queued', 'running', 'done'))
);
INSERT INTO agent_task_queue_old (id, runtime_id, status)
  SELECT id, runtime_id, status FROM agent_task_queue;
DROP TABLE agent_task_queue;
ALTER TABLE agent_task_queue_old RENAME TO agent_task_queue;
