CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_agent_access_grant_audit_lookup
    ON agent_access_grant_audit (workspace_id, task_id, created_at);
