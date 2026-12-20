CREATE INDEX CONCURRENTLY IF NOT EXISTS mmx_context_summary_ws_updated_idx
    ON mmx_context_summary (workspace_id, updated_at DESC);
