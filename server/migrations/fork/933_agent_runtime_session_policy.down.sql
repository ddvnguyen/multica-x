-- M-684 (S2): revert the per-runtime session-management defaults column.
ALTER TABLE agent_runtime DROP COLUMN IF EXISTS session_policy;
