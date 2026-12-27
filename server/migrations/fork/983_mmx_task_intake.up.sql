-- M-1240: deterministic task-start intake (scope/complexity/expected budgets).
-- Own-table rule: no FKs; cleanup is explicit in workspace_delete.sql.
CREATE TABLE mmx_task_intake (
    id                       UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    issue_id                 UUID NOT NULL UNIQUE,
    complexity_tier          TEXT NOT NULL CHECK (complexity_tier IN ('C1','C2','C3','C4','C5')),
    complexity_score         DOUBLE PRECISION NOT NULL DEFAULT 0,
    scope_repos              TEXT[] NOT NULL DEFAULT '{}',
    scope_layer              TEXT NOT NULL DEFAULT '',
    scope_ac_count           INTEGER NOT NULL DEFAULT 0,
    scope_est_files          INTEGER NOT NULL DEFAULT 0,
    expected_worktime_min    DOUBLE PRECISION NOT NULL DEFAULT 0,
    expected_eff_tokens      BIGINT NOT NULL DEFAULT 0,
    expected_turns           INTEGER NOT NULL DEFAULT 0,
    expected_handoffs        INTEGER NOT NULL DEFAULT 0,
    locked_at                TIMESTAMPTZ,
    source                   TEXT NOT NULL DEFAULT 'auto',
    created_at               TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at               TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX mmx_task_intake_issue_idx ON mmx_task_intake (issue_id);
CREATE INDEX mmx_task_intake_tier_idx ON mmx_task_intake (complexity_tier);
EOF