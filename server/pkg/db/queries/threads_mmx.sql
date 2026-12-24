-- name: GetMmxWorkspaceThread :one
SELECT id, workspace_id, project_id, issue_id, allowed_agent_ids, created_at, updated_at
FROM mmx_thread
WHERE workspace_id = $1 AND project_id IS NULL;

-- name: GetMmxProjectThread :one
SELECT id, workspace_id, project_id, issue_id, allowed_agent_ids, created_at, updated_at
FROM mmx_thread
WHERE workspace_id = $1 AND project_id = $2;

-- name: ListMmxThreads :many
SELECT id, workspace_id, project_id, issue_id, allowed_agent_ids, created_at, updated_at
FROM mmx_thread
WHERE workspace_id = $1
ORDER BY created_at;

-- name: GetMmxThreadByID :one
SELECT id, workspace_id, project_id, issue_id, allowed_agent_ids, created_at, updated_at
FROM mmx_thread
WHERE id = $1 AND workspace_id = $2;

-- name: GetMmxThreadByIssueID :one
SELECT id, workspace_id, project_id, issue_id, allowed_agent_ids, created_at, updated_at
FROM mmx_thread
WHERE issue_id = $1 AND workspace_id = $2;

-- name: CreateMmxThread :one
INSERT INTO mmx_thread (workspace_id, project_id, issue_id, allowed_agent_ids)
VALUES ($1, sqlc.narg('project_id')::uuid, $2, COALESCE(sqlc.narg('allowed_agent_ids')::uuid[], '{}'::uuid[]))
RETURNING id, workspace_id, project_id, issue_id, allowed_agent_ids, created_at, updated_at;

-- name: UpdateMmxThreadPolicy :one
UPDATE mmx_thread
SET allowed_agent_ids = $3, updated_at = now()
WHERE id = $1 AND workspace_id = $2
RETURNING id, workspace_id, project_id, issue_id, allowed_agent_ids, created_at, updated_at;

-- name: DeleteMmxThreadsByWorkspace :exec
-- mmx_thread is an MMX-owned table with no FK to workspace (own-table
-- rule). Workspace teardown removes its rows explicitly.
DELETE FROM mmx_thread WHERE workspace_id = $1;

-- name: IsMmxThreadIssue :one
SELECT EXISTS (
    SELECT 1 FROM mmx_thread WHERE issue_id = $1 AND workspace_id = $2
)::boolean;
