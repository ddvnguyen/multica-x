-- M-1339: Role-subtype agents keep their role in agent.tier_role with
-- agent.role NULL, so historical mmx_run_score rows scored them with an empty
-- agent_role. Backfill those rows from the agent's role/tier_role. Idempotent:
-- only rows with an empty/null agent_role and a resolvable agent role change.
UPDATE mmx_run_score r
SET agent_role = COALESCE(NULLIF(a.role, ''), NULLIF(a.tier_role, ''))
FROM agent a
WHERE a.id = r.agent_id
  AND (r.agent_role IS NULL OR r.agent_role = '')
  AND COALESCE(NULLIF(a.role, ''), NULLIF(a.tier_role, '')) IS NOT NULL;
