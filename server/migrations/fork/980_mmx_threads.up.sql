-- M-1062 (Rec 4, Phase 4A): Issue-backed workspace/project Threads.
-- Each Thread is backed by a hidden `issue` row; this table is the only
-- MMX-owned state: scope, backing issue, and the individual agents/roles
-- an owner/admin may trigger from the Thread. No FKs (own-table rule,
-- matching mmx_context_summary): cleanup is explicit in
-- workspace_delete.sql (DeleteWorkspaceLeafData) and thread issues are
-- guarded against manual delete in the issue handlers.
-- The unique scope indexes live in 981/982 (CONCURRENTLY, single-statement
-- files per the migration lint).
CREATE TABLE mmx_thread (
    id                 UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    workspace_id       UUID NOT NULL,
    project_id         UUID NULL,
    issue_id           UUID NOT NULL UNIQUE,
    allowed_agent_ids  UUID[] NOT NULL DEFAULT '{}',
    created_at         TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at         TIMESTAMPTZ NOT NULL DEFAULT now()
);
