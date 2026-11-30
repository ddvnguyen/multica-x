-- M-682: coarse runtime liveness for runtime-less Agent-Roles. A Role has no
-- runtime bound by construction; its effective runtime comes from the members
-- of its role-keyed tiers. One query resolves every requested Role in one
-- round trip: role-keyed tier index -> enabled tier -> enabled member runtime
-- (with the legacy tier.runtime_id fallback when a tier has no members).
-- Only status/last_seen are projected; no runtime configuration is exposed.
--
-- name: ListRoleRuntimeSignals :many
WITH pairs AS (
    SELECT a.id::uuid AS agent_id, r.role_key
    FROM unnest(@agent_ids::uuid[]) WITH ORDINALITY AS a(id, ord)
    JOIN unnest(@role_keys::text[]) WITH ORDINALITY AS r(role_key, ord)
        ON a.ord = r.ord
)
SELECT
    k.agent_id,
    rt.status AS runtime_status,
    rt.last_seen_at AS runtime_last_seen_at
FROM pairs k
JOIN model_tier_role mtr
    ON mtr.workspace_id = @workspace_id::uuid
    AND mtr.role = k.role_key
JOIN model_tier t
    ON t.id = mtr.tier_id
    AND t.workspace_id = @workspace_id::uuid
    AND t.enabled = TRUE
LEFT JOIN model_tier_member m
    ON m.tier_id = t.id
    AND m.enabled = TRUE
LEFT JOIN agent_runtime rt
    ON rt.id = CASE WHEN m.id IS NOT NULL THEN m.runtime_id ELSE t.runtime_id END
    AND rt.workspace_id = @workspace_id::uuid
WHERE m.id IS NOT NULL OR t.runtime_id IS NOT NULL;
