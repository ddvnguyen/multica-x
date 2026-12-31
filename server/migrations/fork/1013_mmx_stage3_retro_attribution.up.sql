-- M-1280 (M-1258 stage 3): retro events, skill attribution, identity/context
-- signals. Own-table rule: no FKs; cleanup is explicit in the fork-owned
-- delete helpers (context_summary_mmx.go).

-- Retro events are the immutable ledger of downstream quality signals. A
-- unique source-event key makes every webhook / status transition idempotent;
-- the cumulative adjustment is recomputed from the ledger and clamped to
-- [-30, +10]. raw_score is never mutated by retro.
CREATE TABLE mmx_retro_event (
    id               UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    workspace_id     UUID NOT NULL,
    issue_id         UUID NOT NULL,
    source_event_key TEXT NOT NULL UNIQUE,
    kind             TEXT NOT NULL CHECK (kind IN ('pr_approved', 'pr_request_changes', 'owner_done', 'reopen')),
    delta            INTEGER NOT NULL,
    created_at       TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX idx_mmx_retro_event_issue ON mmx_retro_event(issue_id);
CREATE INDEX idx_mmx_retro_event_workspace ON mmx_retro_event(workspace_id);

-- A candidate that keeps failing scoring is parked after a few attempts so it
-- cannot occupy one of the 50 batch slots forever and starve newer tasks.
CREATE TABLE mmx_run_score_failure (
    task_id        UUID PRIMARY KEY,
    workspace_id   UUID NOT NULL,
    issue_id       UUID,
    attempts       INTEGER NOT NULL DEFAULT 1,
    last_error     TEXT NOT NULL DEFAULT '',
    last_failed_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX idx_mmx_run_score_failure_workspace ON mmx_run_score_failure(workspace_id);

ALTER TABLE mmx_run_score
    ADD COLUMN IF NOT EXISTS skills_injected_names TEXT[],
    ADD COLUMN IF NOT EXISTS mcp_servers_attached TEXT[],
    ADD COLUMN IF NOT EXISTS l5_tokens BIGINT;
