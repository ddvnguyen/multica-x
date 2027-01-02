CREATE INDEX CONCURRENTLY IF NOT EXISTS activity_log_agent_workspace_action_created_idx
    ON activity_log (workspace_id, action, created_at DESC)
    WHERE actor_type = 'agent' AND action IN ('status_changed', 'assignee_changed');
