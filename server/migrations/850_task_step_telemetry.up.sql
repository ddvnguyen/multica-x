-- M-774: Per-step telemetry for trajectory and context analytics.
--
-- task_step_telemetry captures per-LLM-step usage, timing, and compaction events
-- for the Trajectory and Context workbench. This is Tier-2a data; Tier-1 runtimes
-- only have ContextReceipt and stream tokens.
CREATE TABLE task_step_telemetry (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    task_id UUID NOT NULL REFERENCES agent_task_queue(id) ON DELETE CASCADE,
    seq INTEGER NOT NULL,
    step_index INTEGER NOT NULL,
    event_kind TEXT NOT NULL,
    model TEXT,
    input_tokens BIGINT NOT NULL DEFAULT 0,
    output_tokens BIGINT NOT NULL DEFAULT 0,
    cache_read_tokens BIGINT NOT NULL DEFAULT 0,
    cache_write_tokens BIGINT NOT NULL DEFAULT 0,
    context_tokens BIGINT NOT NULL DEFAULT 0,
    duration_ms BIGINT,
    metadata JSONB,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- Add original_output_bytes to task_message for tool result truncation tracking.
ALTER TABLE task_message ADD COLUMN IF NOT EXISTS original_output_bytes INTEGER;