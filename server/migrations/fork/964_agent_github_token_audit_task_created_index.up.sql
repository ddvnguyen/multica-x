-- Single statement: CREATE INDEX CONCURRENTLY cannot run inside a transaction
-- or share a multi-command migration file.
--
-- Serves the per-task audit lookup of the mmx-agent credential broker (M-940 S1).
CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_agent_github_token_audit_task_created
    ON agent_github_token_audit (task_id, created_at DESC);
