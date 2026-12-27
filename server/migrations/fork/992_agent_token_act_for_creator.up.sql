-- M-1195: let an approved mag_ token say "the Owner asked for this", only when
-- its creator is still a workspace owner and the request carries the mark.
-- Default FALSE leaves every existing token unchanged.
ALTER TABLE agent_token ADD COLUMN IF NOT EXISTS act_for_creator BOOLEAN NOT NULL DEFAULT FALSE;

-- Small audit table keeping the token and the issue/comment behind each such
-- action, so "who asked" is reconstructable after the fact. Relationships are
-- enforced in application code (no FKs in migrations).
CREATE TABLE IF NOT EXISTS agent_token_acting_record (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    workspace_id UUID NOT NULL,
    agent_token_id UUID NOT NULL,
    issue_id UUID,
    comment_id UUID,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
