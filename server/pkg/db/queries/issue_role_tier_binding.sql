-- M-958: Sticky (issue, agent) → (tier, member) binding for tier identity.
-- PRIMARY KEY (issue_id, agent_id): one binding per issue per agent.
-- bound_by tracks creation mode: 'auto' for auto-tier, 'explicit' for @Role#tier.
-- No FKs per repo rule.

-- name: UpsertIssueRoleTierBinding :one
INSERT INTO issue_role_tier_binding (issue_id, agent_id, tier_id, tier_member_id, bound_by, updated_at)
VALUES ($1, $2, $3, $4, $5, now())
ON CONFLICT (issue_id, agent_id) 
DO UPDATE SET 
    tier_id = EXCLUDED.tier_id,
    tier_member_id = EXCLUDED.tier_member_id,
    bound_by = EXCLUDED.bound_by,
    updated_at = now()
RETURNING *;

-- name: GetIssueRoleTierBinding :one
SELECT * FROM issue_role_tier_binding
WHERE issue_id = $1 AND agent_id = $2;

-- name: DeleteIssueRoleTierBinding :exec
DELETE FROM issue_role_tier_binding
WHERE issue_id = $1 AND agent_id = $2;

-- name: ListIssueRoleTierBindingsByIssue :many
SELECT * FROM issue_role_tier_binding
WHERE issue_id = $1
ORDER BY agent_id ASC;

-- name: ListIssueRoleTierBindingsByTier :many
SELECT * FROM issue_role_tier_binding
WHERE tier_id = $1
ORDER BY agent_id ASC;
