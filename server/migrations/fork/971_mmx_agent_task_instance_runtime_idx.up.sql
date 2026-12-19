CREATE INDEX CONCURRENTLY IF NOT EXISTS mmx_agent_task_instance_runtime_idx
    ON mmx_agent_task_instance (runtime_id, instance_id);
