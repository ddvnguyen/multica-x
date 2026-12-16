-- M-684 (S2): per-runtime session-management defaults.
--
-- Agent > Runtime > BuiltinDefaults is the only hierarchy (Owner decision
-- 01a22cdb): a runtime holds the shared defaults for the harness it runs, and an
-- agent may override any single field. There is deliberately no workspace-level
-- layer. Nullable and additive: an unset policy reads exactly as the S1
-- built-ins, so old rows and old daemons are unchanged.
ALTER TABLE agent_runtime ADD COLUMN IF NOT EXISTS session_policy JSONB;
