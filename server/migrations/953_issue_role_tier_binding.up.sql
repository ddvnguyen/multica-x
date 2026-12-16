-- M-958: Add issue_role_tier_binding table for sticky (issue, agent) → (tier, member) identity.
-- PRIMARY KEY (issue_id, agent_id): one binding per issue per agent.
-- bound_by tracks how the binding was created: 'auto' for auto-tier, 'explicit' for user @Role#tier.
-- No FKs per repo rule (additive, loose coupling).
CREATE TABLE IF NOT EXISTS issue_role_tier_binding (
    issue_id UUID NOT NULL,
    agent_id UUID NOT NULL,
    tier_id UUID NOT NULL,
    tier_member_id UUID,
    bound_by TEXT NOT NULL DEFAULT 'auto' CHECK (bound_by IN ('auto', 'explicit')),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (issue_id, agent_id)
);

-- Index for common lookup pattern: find binding for (issue, agent).
CREATE INDEX IF NOT EXISTS idx_issue_role_tier_binding_issue_agent ON issue_role_tier_binding(issue_id, agent_id);
