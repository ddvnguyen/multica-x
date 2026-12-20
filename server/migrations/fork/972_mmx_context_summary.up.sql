CREATE TABLE mmx_context_summary (
    id                 UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    workspace_id       UUID NOT NULL,
    scope_type         TEXT NOT NULL CHECK (scope_type IN ('issue', 'thread')),
    scope_id           UUID NOT NULL,
    summary_md         TEXT NOT NULL,
    watermark_item_id  UUID,
    watermark_at       TIMESTAMPTZ NOT NULL,
    source_count       INTEGER NOT NULL DEFAULT 0,
    model              TEXT NOT NULL,
    created_at         TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at         TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (workspace_id, scope_type, scope_id)
);
