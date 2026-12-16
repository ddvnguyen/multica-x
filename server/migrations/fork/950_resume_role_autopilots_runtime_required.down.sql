-- M-928 resume is intentionally irreversible: re-pausing Role-assigned
-- autopilots for agent_runtime_required would re-introduce the stranded state
-- this migration cleans up. This down migration is a no-op so the migration
-- can be ratcheted forward only.
SELECT 1;
