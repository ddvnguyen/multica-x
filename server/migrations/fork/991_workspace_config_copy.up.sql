-- S4 (M-1135): a linked workspace inherits agents and skills as copies.
-- Each copy keeps its own history and carries the source row id. The mapping
-- lives in a fork-owned table (own-table rule) so upstream agent/skill tables
-- and their sqlc queries stay untouched. workspace_id cascades on workspace
-- deletion; source rows are not FK'd so a source delete leaves the copy in
-- place (archived for agents, editable for everything).
CREATE TABLE IF NOT EXISTS workspace_config_copy (
    workspace_id UUID NOT NULL REFERENCES workspace(id) ON DELETE CASCADE,
    kind TEXT NOT NULL CHECK (kind IN ('agent', 'skill')),
    source_id UUID NOT NULL,
    target_id UUID NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (workspace_id, kind, source_id),
    UNIQUE (workspace_id, kind, target_id)
);
