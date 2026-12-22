-- M-1062: one Workspace thread (all projects) per workspace.
CREATE UNIQUE INDEX CONCURRENTLY IF NOT EXISTS mmx_thread_workspace_unique_idx
    ON mmx_thread (workspace_id)
    WHERE project_id IS NULL;
