CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_agent_access_grant_active
    ON agent_access_grant (expires_at)
    WHERE revoked_at IS NULL;
