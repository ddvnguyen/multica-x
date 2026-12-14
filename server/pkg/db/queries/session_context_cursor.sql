-- name: UpsertSessionContextCursor :exec
INSERT INTO session_context_cursor (workspace_id, provider, session_id, part, hash, composed_at)
VALUES ($1, $2, $3, $4, $5, $6)
ON CONFLICT (workspace_id, provider, session_id, part)
DO UPDATE SET hash = EXCLUDED.hash, composed_at = EXCLUDED.composed_at;

-- name: GetSessionContextCursorBySession :many
SELECT part, hash
FROM session_context_cursor
WHERE workspace_id = $1 AND provider = $2 AND session_id = $3;

-- name: DeleteSessionContextCursorBySession :exec
DELETE FROM session_context_cursor
WHERE workspace_id = $1 AND provider = $2 AND session_id = $3;
