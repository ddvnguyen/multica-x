-- M-1208: autopilot session reuse state.
CREATE TABLE IF NOT EXISTS mmx_autopilot_session_override (
    autopilot_id UUID PRIMARY KEY,
    workspace_id UUID NOT NULL,
    mode TEXT NOT NULL CHECK (mode IN ('inherit','shared','fresh')),
    session_group TEXT NOT NULL DEFAULT '',
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE IF NOT EXISTS mmx_autopilot_session_state (
    workspace_id UUID NOT NULL,
    agent_id UUID NOT NULL,
    session_key TEXT NOT NULL,
    session_id TEXT NOT NULL,
    runtime_id UUID NOT NULL,
    work_dir TEXT NOT NULL DEFAULT '',
    prior_model TEXT NOT NULL DEFAULT '',
    reuse_count INT NOT NULL DEFAULT 1,
    last_context_tokens BIGINT NOT NULL DEFAULT 0,
    last_ended_at TIMESTAMPTZ NOT NULL,
    last_task_id UUID NOT NULL,
    last_status TEXT NOT NULL,
    last_failure_reason TEXT NOT NULL DEFAULT '',
    prompt_fingerprint TEXT NOT NULL DEFAULT '',
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (workspace_id, agent_id, session_key)
);
