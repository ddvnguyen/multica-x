-- name: CreateAgentToken :one
INSERT INTO agent_token (workspace_id, agent_id, user_id, name, token_hash, token_prefix, expires_at)
VALUES ($1, $2, $3, $4, $5, $6, $7)
RETURNING *;

-- name: GetAgentTokenByHash :one
-- Active means not revoked and not expired; middleware.Auth uses this to
-- authenticate mag_ credentials and refuses everything else.
SELECT * FROM agent_token
WHERE token_hash = $1
  AND revoked = FALSE
  AND expires_at > now();

-- name: ListAgentTokensByAgent :many
SELECT * FROM agent_token
WHERE agent_id = $1
ORDER BY created_at DESC;

-- name: RevokeAgentToken :one
-- Revoking a token that does not exist for the agent returns no rows, so the
-- handler can answer 404 instead of a silent success. The agent_id predicate
-- also keeps one workspace's member from revoking another agent's token id.
UPDATE agent_token
SET revoked = TRUE
WHERE id = $1 AND agent_id = $2
RETURNING id;
UPDATE agent_token
SET revoked = TRUE
WHERE id = $1 AND agent_id = $2;

-- name: UpdateAgentTokenLastUsed :exec
UPDATE agent_token
SET last_used_at = now()
WHERE id = $1;