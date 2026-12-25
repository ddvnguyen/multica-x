-- S3 (M-1135): link a workspace to a source workspace and inherit its tiers
-- and tier roles. No chains: a workspace has at most one source, and a linked
-- workspace cannot itself be a source.
CREATE TABLE IF NOT EXISTS workspace_config_link (
    workspace_id UUID PRIMARY KEY,
    source_workspace_id UUID NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS idx_workspace_config_link_source
    ON workspace_config_link (source_workspace_id);
