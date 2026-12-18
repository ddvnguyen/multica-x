-- name: InsertAgentGitHubTokenAudit :one
INSERT INTO agent_github_token_audit (
    workspace_id,
    task_id,
    agent_id,
    user_id,
    app_slug,
    installation_id,
    owner,
    repos,
    permissions,
    token_expires_at,
    outcome,
    reason
) VALUES (
    $1,
    $2,
    $3,
    $4,
    $5,
    $6,
    $7,
    $8,
    $9,
    $10,
    $11,
    $12
)
RETURNING *;
