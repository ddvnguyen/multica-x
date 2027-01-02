CREATE INDEX CONCURRENTLY IF NOT EXISTS mmx_run_score_workspace_created_idx
    ON mmx_run_score (workspace_id, created_at DESC);
