-- M-774 / MUL-148: Per-execution-unit telemetry for token/cost/duration tracking.
--
-- task_telemetry records one row per AgentBackend.Execute attempt. Unlike
-- task_step_telemetry (which fires per LLM step), this fires once per execution
-- attempt and captures the aggregated token usage and wall-clock duration for the
-- full attempt.
--
-- No foreign keys per AGENTS.md policy.
CREATE TABLE task_telemetry (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    task_id UUID NOT NULL,
    runtime TEXT NOT NULL DEFAULT '',
    model TEXT NOT NULL DEFAULT '',
    input_tokens BIGINT NOT NULL DEFAULT 0,
    output_tokens BIGINT NOT NULL DEFAULT 0,
    cache_read_tokens BIGINT NOT NULL DEFAULT 0,
    cache_write_tokens BIGINT NOT NULL DEFAULT 0,
    total_tokens BIGINT NOT NULL DEFAULT 0,
    cost_usd_ticks BIGINT,
    duration_ms BIGINT NOT NULL DEFAULT 0,
    session_id TEXT NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
