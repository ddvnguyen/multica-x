CREATE UNIQUE INDEX CONCURRENTLY IF NOT EXISTS mmx_orchestrator_wake_batch_dedupe_idx
    ON mmx_orchestrator_wake_batch (workspace_id, issue_id, condition)
    WHERE status IN ('pending','delivering','deferred');
