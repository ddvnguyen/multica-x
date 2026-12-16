-- M-830: per-part turn-prompt context cursor committed at terminal completion.
-- One row per (workspace, provider, session, part); upserted on completion so
-- crashes and mid-run retries never advance the cursor past what the model saw.
CREATE TABLE session_context_cursor (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    workspace_id UUID NOT NULL REFERENCES workspace(id) ON DELETE CASCADE,
    provider TEXT NOT NULL,
    session_id TEXT NOT NULL,
    part TEXT NOT NULL,
    hash TEXT NOT NULL,
    composed_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (workspace_id, provider, session_id, part)
);
CREATE INDEX session_context_cursor_lookup_idx
    ON session_context_cursor (workspace_id, provider, session_id);
