-- M-1258 stage 3: intake rows can exist before a profile is set (lock on
-- in_progress), so tier and expected budgets stay NULL until a PUT sets them.
ALTER TABLE mmx_task_intake
    ALTER COLUMN complexity_tier DROP NOT NULL,
    ALTER COLUMN complexity_score DROP DEFAULT, ALTER COLUMN complexity_score DROP NOT NULL,
    ALTER COLUMN scope_ac_count DROP DEFAULT, ALTER COLUMN scope_ac_count DROP NOT NULL,
    ALTER COLUMN scope_est_files DROP DEFAULT, ALTER COLUMN scope_est_files DROP NOT NULL,
    ALTER COLUMN expected_worktime_min DROP DEFAULT, ALTER COLUMN expected_worktime_min DROP NOT NULL,
    ALTER COLUMN expected_turns DROP DEFAULT, ALTER COLUMN expected_turns DROP NOT NULL,
    ALTER COLUMN expected_handoffs DROP DEFAULT, ALTER COLUMN expected_handoffs DROP NOT NULL;

-- Per-task scoring failure ledger. A task whose scoring keeps failing stops
-- being a candidate after the attempt cap, so it cannot starve newer tasks.
CREATE TABLE mmx_run_score_failure (
    task_id       UUID PRIMARY KEY,
    attempts      INTEGER NOT NULL DEFAULT 0,
    last_error    TEXT NOT NULL DEFAULT '',
    updated_at    TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- Retro events (PR review and Owner done/reopen). source_key is the
-- idempotency key: replaying the same source event never double-counts.
CREATE TABLE mmx_retro_event (
    id            UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    workspace_id  UUID NOT NULL,
    issue_id      UUID NOT NULL,
    kind          TEXT NOT NULL CHECK (kind IN ('owner_done', 'owner_reopen')),
    delta         INTEGER NOT NULL,
    source_key    TEXT NOT NULL UNIQUE,
    created_at    TIMESTAMPTZ NOT NULL DEFAULT now()
);
