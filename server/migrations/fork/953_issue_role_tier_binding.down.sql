-- M-958: Revert issue_role_tier_binding table.
DROP INDEX IF EXISTS idx_issue_role_tier_binding_issue_agent;
DROP TABLE IF EXISTS issue_role_tier_binding;
