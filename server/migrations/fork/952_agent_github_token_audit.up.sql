-- M-940 S1: audit trail for the mmx-agent GitHub credential broker.
-- One row per broker decision; a successful mint writes exactly one row with
-- outcome 'minted'. No foreign keys so the audit survives task/agent deletion.
CREATE TABLE IF NOT EXISTS agent_github_token_audit (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    workspace_id UUID NOT NULL,
    task_id UUID NOT NULL,
    agent_id UUID NOT NULL,
    user_id UUID,
    app_slug TEXT NOT NULL,
    installation_id BIGINT NOT NULL DEFAULT 0,
    owner TEXT NOT NULL DEFAULT '',
    repos TEXT[] NOT NULL DEFAULT '{}',
    permissions JSONB NOT NULL DEFAULT '{}'::jsonb,
    token_expires_at TIMESTAMPTZ,
    outcome TEXT NOT NULL CHECK (outcome IN ('minted', 'refused', 'failed')),
    reason TEXT NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS idx_agent_github_token_audit_task_created
    ON agent_github_token_audit (task_id, created_at DESC);

CREATE INDEX IF NOT EXISTS idx_agent_github_token_audit_workspace_created
    ON agent_github_token_audit (workspace_id, created_at DESC);
