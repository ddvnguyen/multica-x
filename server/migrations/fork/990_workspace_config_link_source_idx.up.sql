-- S3 (M-1135): index for source lookups (CONCURRENTLY, own file).
CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_workspace_config_link_source
    ON workspace_config_link (source_workspace_id);
