-- M-959: roll back the cost-model columns and the lease ledger. Down-only,
-- matching the app-layer cleanup: lease rows reference tier/member rows but
-- carry no FK, so they are dropped with the table.
DROP TABLE IF EXISTS tier_session_lease;
ALTER TABLE model_tier DROP COLUMN IF EXISTS cost_config;
ALTER TABLE model_tier DROP COLUMN IF EXISTS cost_model;