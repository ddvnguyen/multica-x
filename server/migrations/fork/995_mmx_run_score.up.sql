-- M-1240: per-run telemetry & scoring row. Own-table rule: no FKs.
CREATE TABLE mmx_run_score (
    id                       UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    task_id                  UUID NOT NULL UNIQUE,
    issue_id                 UUID,
    workspace_id             UUID NOT NULL,
    agent_id                 UUID,
    agent_role               TEXT NOT NULL DEFAULT '',
    runtime_id               UUID,
    tier_id                  UUID,
    model_id                 TEXT NOT NULL DEFAULT '',
    model_quality            TEXT NOT NULL DEFAULT '',
    warm_session             BOOLEAN NOT NULL DEFAULT false,
    complexity_tier          TEXT NOT NULL DEFAULT '',

    -- runtime (timerun)
    queue_wait_sec           DOUBLE PRECISION NOT NULL DEFAULT 0,
    wall_clock_sec           DOUBLE PRECISION NOT NULL DEFAULT 0,
    active_worktime_sec      DOUBLE PRECISION NOT NULL DEFAULT 0,
    time_to_first_output_sec DOUBLE PRECISION NOT NULL DEFAULT 0,
    worktime_ratio           DOUBLE PRECISION NOT NULL DEFAULT 0,
    lease_extensions_count   INTEGER NOT NULL DEFAULT 0,

    -- token & cost
    input_tokens             BIGINT NOT NULL DEFAULT 0,
    output_tokens            BIGINT NOT NULL DEFAULT 0,
    cache_read_tokens        BIGINT NOT NULL DEFAULT 0,
    cache_write_tokens       BIGINT NOT NULL DEFAULT 0,
    cache_hit_ratio          DOUBLE PRECISION NOT NULL DEFAULT 0,
    effective_tokens         BIGINT NOT NULL DEFAULT 0,
    cost_usd_est             DOUBLE PRECISION NOT NULL DEFAULT 0,
    cost_model               TEXT NOT NULL DEFAULT '',
    cost_per_complexity      DOUBLE PRECISION NOT NULL DEFAULT 0,
    init_context_tokens      BIGINT NOT NULL DEFAULT 0,
    init_budget_ok           BOOLEAN NOT NULL DEFAULT true,
    context_peak_pct         DOUBLE PRECISION NOT NULL DEFAULT 0,

    -- turns & depth
    turns_count              INTEGER NOT NULL DEFAULT 0,
    steps_count              INTEGER NOT NULL DEFAULT 0,
    turns_ratio              DOUBLE PRECISION NOT NULL DEFAULT 0,
    compaction_count         INTEGER NOT NULL DEFAULT 0,
    subagent_spawns          INTEGER NOT NULL DEFAULT 0,

    -- tools & mcps
    tools_used_json          JSONB NOT NULL DEFAULT '{}'::jsonb,
    mcp_servers_used         TEXT[] NOT NULL DEFAULT '{}',
    total_tool_calls         INTEGER NOT NULL DEFAULT 0,
    tool_error_count         INTEGER NOT NULL DEFAULT 0,
    tool_error_rate          DOUBLE PRECISION NOT NULL DEFAULT 0,
    repeat_tool_loops        INTEGER NOT NULL DEFAULT 0,

    -- skills
    skills_injected          INTEGER NOT NULL DEFAULT 0,
    skills_loaded            INTEGER NOT NULL DEFAULT 0,
    skill_utilization_ratio  DOUBLE PRECISION NOT NULL DEFAULT 0,

    -- identity & role behavior
    identity_behavior_json   JSONB NOT NULL DEFAULT '{}'::jsonb,
    identity_score           INTEGER NOT NULL DEFAULT 0,

    -- outcome & scoring
    outcome_class            TEXT NOT NULL DEFAULT '',
    infra_failure            BOOLEAN NOT NULL DEFAULT false,
    ci_first_pass            BOOLEAN NOT NULL DEFAULT false,
    ac_evidence_ratio        DOUBLE PRECISION NOT NULL DEFAULT 0,
    tests_executed_ratio     DOUBLE PRECISION NOT NULL DEFAULT 0,
    handoffs_count           INTEGER NOT NULL DEFAULT 0,
    retro_adjustment         INTEGER NOT NULL DEFAULT 0,
    raw_score                INTEGER NOT NULL DEFAULT 0,
    expected_score           INTEGER NOT NULL DEFAULT 0,
    harness_lift             INTEGER NOT NULL DEFAULT 0,
    model_adj_score          INTEGER NOT NULL DEFAULT 0,
    model_fit                TEXT NOT NULL DEFAULT '',

    fast_path                BOOLEAN NOT NULL DEFAULT false,
    created_at               TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at               TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX mmx_run_score_task_idx ON mmx_run_score (task_id);
CREATE INDEX mmx_run_score_issue_idx ON mmx_run_score (issue_id);
CREATE INDEX mmx_run_score_workspace_idx ON mmx_run_score (workspace_id);
CREATE INDEX mmx_run_score_complexity_idx ON mmx_run_score (complexity_tier);
CREATE INDEX mmx_run_score_created_idx ON mmx_run_score (created_at);
