-- Add a dedicated host_telemetry jsonb column on agent_runtime so heartbeat
-- host snapshots survive the 10m UpsertAgentRuntime* refreshes (which
-- overwrite metadata = EXCLUDED.metadata) and can be throttled independently
-- of the batched heartbeat scheduler (M-832).
ALTER TABLE agent_runtime ADD COLUMN IF NOT EXISTS host_telemetry jsonb;