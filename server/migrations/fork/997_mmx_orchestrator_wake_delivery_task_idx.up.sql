CREATE INDEX CONCURRENTLY IF NOT EXISTS mmx_orchestrator_wake_delivery_task_idx
    ON mmx_orchestrator_wake_delivery (task_id, status)
    WHERE status = 'pending';
