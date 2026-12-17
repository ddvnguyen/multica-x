-- M-959: a daemon/dashboard lookup by (runtime, model) for the lease ledger.
CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_tier_session_lease_runtime_model
    ON tier_session_lease (runtime_id, model, expires_at DESC);