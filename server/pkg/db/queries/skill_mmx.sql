-- name: GetSkillLoadMode :one
SELECT load_mode FROM mmx_agent_skill_load_mode
WHERE agent_id = $1 AND skill_id = $2;

-- name: ListSkillLoadModesByAgent :many
SELECT skill_id, load_mode FROM mmx_agent_skill_load_mode
WHERE agent_id = $1;

-- name: SetSkillLoadMode :exec
INSERT INTO mmx_agent_skill_load_mode (agent_id, skill_id, load_mode)
VALUES ($1, $2, $3)
ON CONFLICT (agent_id, skill_id)
DO UPDATE SET load_mode = EXCLUDED.load_mode;

-- name: DeleteSkillLoadMode :exec
DELETE FROM mmx_agent_skill_load_mode
WHERE agent_id = $1 AND skill_id = $2;

-- M-1071 read-only catalog. The search deliberately returns no SKILL.md body:
-- a names/description/revision index is what the Codemode discovery step needs,
-- and loading a body is a separate, explicit call (GetSkillByWorkspaceAndName
-- already exists upstream and returns content + revision).
-- name: MmxSearchSkillCatalog :many
SELECT id, name, description, revision
FROM skill
WHERE workspace_id = $1
  AND ($2::text = '' OR name ILIKE '%' || $2::text || '%'
       OR description ILIKE '%' || $2::text || '%')
ORDER BY name ASC
LIMIT $3;

-- name: MmxCountWorkspaceSkills :one
SELECT count(*)::int AS count FROM skill WHERE workspace_id = $1;

-- Optional supporting-file load by name. SKILL.md itself is the skill row's
-- content column, so only extra files need this lookup.
-- name: MmxGetSkillFileByPath :one
SELECT path, content FROM skill_file
WHERE skill_id = $1 AND path = $2;
