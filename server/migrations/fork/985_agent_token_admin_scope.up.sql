-- M-1145: explicit admin scope for mag_ agent tokens. Default FALSE leaves every
-- existing token unchanged (they keep the old worker permissions). Only a
-- workspace owner can mint a scoped token (POST /api/agents/{id}/tokens with
-- scope:"admin"); the scope travels to handlers as the server-set header
-- X-Actor-Scope: admin and lets the token call the config routes otherwise
-- reserved for human-prompted trusted runs, with an audit log line per action.
-- RequireHumanActor routes (tokens, members, billing, ...) still refuse it.
ALTER TABLE agent_token ADD COLUMN IF NOT EXISTS admin_scope BOOLEAN NOT NULL DEFAULT FALSE;
