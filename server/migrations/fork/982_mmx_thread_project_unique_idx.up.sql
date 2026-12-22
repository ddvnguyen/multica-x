-- M-1062: one Thread per project.
CREATE UNIQUE INDEX CONCURRENTLY IF NOT EXISTS mmx_thread_project_unique_idx
    ON mmx_thread (workspace_id, project_id)
    WHERE project_id IS NOT NULL;
