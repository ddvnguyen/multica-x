-- S1 (M-1135): index for shared-copy lookups.
CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_runtime_profile_source_profile
    ON runtime_profile(source_profile_id);
