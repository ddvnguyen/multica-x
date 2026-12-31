-- Batch lookups for agent_preset resolution in comment mention triggers.

-- name: ListAgentPresetsWithTierByIDs :many
SELECT
    p.id,
    p.agent_id,
    COALESCE(t.name, '')::text AS tier_name
FROM agent_preset p
JOIN model_tier t ON t.id = p.tier_id AND t.workspace_id = p.workspace_id
WHERE p.id = ANY(@ids::uuid[]) AND p.workspace_id = @workspace_id;

-- name: ListAgentPresetAliasesByLegacyAgentIDs :many
SELECT
    p.legacy_agent_id,
    count(*)::bigint AS alias_count,
    min(p.agent_id::text)::uuid AS canonical_agent_id,
    COALESCE(min(t.name), '')::text AS tier_name
FROM agent_preset p
LEFT JOIN model_tier t ON t.id = p.tier_id AND t.workspace_id = p.workspace_id
WHERE p.workspace_id = @workspace_id
  AND p.legacy_agent_id = ANY(@legacy_agent_ids::uuid[])
GROUP BY p.legacy_agent_id;
