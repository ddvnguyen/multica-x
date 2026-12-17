-- name: GetOwnerPresenceState :one
SELECT workspace_id, last_state, last_state_since, last_digest_at
FROM owner_presence_state
WHERE workspace_id = $1;

-- name: UpsertOwnerPresenceState :exec
INSERT INTO owner_presence_state (workspace_id, last_state, last_state_since, last_digest_at)
VALUES ($1, $2, $3, $4)
ON CONFLICT (workspace_id) DO UPDATE
SET last_state = EXCLUDED.last_state,
    last_state_since = EXCLUDED.last_state_since,
    last_digest_at = COALESCE(EXCLUDED.last_digest_at, owner_presence_state.last_digest_at);
