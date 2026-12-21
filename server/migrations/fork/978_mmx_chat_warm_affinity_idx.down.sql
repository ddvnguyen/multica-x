-- M-1067: rollback of 978_mmx_chat_warm_affinity_idx.up.sql.
DROP INDEX IF EXISTS idx_agent_task_queue_chat_session_terminal;
