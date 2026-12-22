-- M-1067: an index for the chat warm-affinity lookups. The enqueue-time
-- chat path scans one chat session's tasks by terminal time; the index keeps
-- that O(history) scan cheap without adding a table or a column.
CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_agent_task_queue_chat_session_terminal
    ON agent_task_queue (chat_session_id, completed_at DESC)
    WHERE chat_session_id IS NOT NULL;
