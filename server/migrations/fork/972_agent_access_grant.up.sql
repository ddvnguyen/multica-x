-- M-940 S2: audit + active-grant tracking for temporary *.ddvnguyen.com access.
CREATE TABLE IF NOT EXISTS agent_access_grant (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    workspace_id UUID NOT NULL,
    task_id UUID NOT NULL,
    agent_id UUID NOT NULL,
    user_id UUID,
    host TEXT NOT NULL,
    cf_service_token_id TEXT NOT NULL DEFAULT '',
    client_id TEXT NOT NULL DEFAULT '',
    expires_at TIMESTAMPTZ,
    revoked_at TIMESTAMPTZ,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE IF NOT EXISTS agent_access_grant_audit (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    workspace_id UUID NOT NULL,
    task_id UUID NOT NULL,
    agent_id UUID NOT NULL,
    user_id UUID,
    host TEXT NOT NULL DEFAULT '',
    cf_service_token_id TEXT NOT NULL DEFAULT '',
    client_id TEXT NOT NULL DEFAULT '',
    outcome TEXT NOT NULL CHECK (outcome IN ('minted', 'refused', 'failed', 'revoked')),
    reason TEXT NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- Compatibility views for alternate audit table names.
CREATE OR REPLACE VIEW agent_web_access_audit AS SELECT * FROM agent_access_grant_audit;
CREATE OR REPLACE VIEW agent_access_token_audit AS SELECT * FROM agent_access_grant_audit;
