-- S3 (M-1135): link a workspace to a source workspace for inheriting tiers
-- and tier roles. No chains.

-- name: GetWorkspaceConfigLink :one
SELECT * FROM workspace_config_link
WHERE workspace_id = $1;

-- name: GetWorkspaceConfigLinkBySource :many
SELECT * FROM workspace_config_link
WHERE source_workspace_id = $1;

-- name: CreateWorkspaceConfigLink :one
INSERT INTO workspace_config_link (workspace_id, source_workspace_id)
VALUES ($1, $2)
ON CONFLICT (workspace_id) DO UPDATE SET source_workspace_id = EXCLUDED.source_workspace_id, updated_at = now()
RETURNING *;

-- name: DeleteWorkspaceConfigLink :execrows
DELETE FROM workspace_config_link
WHERE workspace_id = $1;
