-- M-902: Complexity/Scope select migration + verbatim Owner decision quote.
--
-- 1. issue_decision_record.owner_quote stores the cited human comment (or the
--    answered ask-card mirror text) verbatim; prompts render a capped excerpt.
ALTER TABLE issue_decision_record
    ADD COLUMN IF NOT EXISTS owner_quote TEXT NOT NULL DEFAULT '';

-- 2. Migrate number-typed difficulty definitions to select definitions with
--    deterministic option metadata, backfilling existing numeric issue values
--    to the matching select option IDs. Only number-typed defs are touched: a
--    workspace that already runs a select-typed important_level/complexity
--    keeps it. The marker key m902_number_to_select lets the down migration
--    reverse exactly what the up migration did.
DO $$
DECLARE
    r RECORD;
    opt_ids uuid[];
    cfg jsonb;
    n_opts int;
BEGIN
    -- important_level: Small(1)..System(5)
    FOR r IN SELECT id, workspace_id FROM issue_property
              WHERE archived_at IS NULL AND type = 'number' AND lower(name) = 'important_level'
    LOOP
        SELECT ARRAY[gen_random_uuid(), gen_random_uuid(), gen_random_uuid(), gen_random_uuid(), gen_random_uuid()] INTO opt_ids;
        cfg := jsonb_build_object(
            'm902_number_to_select', true,
            'options', jsonb_build_array(
                jsonb_build_object('id', opt_ids[1], 'name', 'Small(1)', 'color', '#94a3b8'),
                jsonb_build_object('id', opt_ids[2], 'name', 'Wide(2)', 'color', '#38bdf8'),
                jsonb_build_object('id', opt_ids[3], 'name', 'Project(3)', 'color', '#f59e0b'),
                jsonb_build_object('id', opt_ids[4], 'name', 'Multiple(4)', 'color', '#f97316'),
                jsonb_build_object('id', opt_ids[5], 'name', 'System(5)', 'color', '#ef4444')
            ));
        UPDATE issue_property SET type = 'select', config = cfg, updated_at = now() WHERE id = r.id;
        n_opts := 5;
        UPDATE issue SET properties = jsonb_set(
                properties, ARRAY[r.id::text],
                to_jsonb((opt_ids[(properties ->> r.id::text)::int])::text), true),
            revision = revision + 1, updated_at = now()
            WHERE workspace_id = r.workspace_id
              AND properties ? r.id::text
              AND (properties ->> r.id::text) ~ '^([1-9]|10)$'
              AND (properties ->> r.id::text)::int BETWEEN 1 AND n_opts;
    END LOOP;

    -- complexity: Low-1..Extreme-10
    FOR r IN SELECT id, workspace_id FROM issue_property
              WHERE archived_at IS NULL AND type = 'number' AND lower(name) = 'complexity'
    LOOP
        SELECT ARRAY[gen_random_uuid(), gen_random_uuid(), gen_random_uuid(), gen_random_uuid(), gen_random_uuid(),
                     gen_random_uuid(), gen_random_uuid(), gen_random_uuid(), gen_random_uuid(), gen_random_uuid()] INTO opt_ids;
        cfg := jsonb_build_object(
            'm902_number_to_select', true,
            'options', jsonb_build_array(
                jsonb_build_object('id', opt_ids[1], 'name', 'Low-1', 'color', '#4ade80'),
                jsonb_build_object('id', opt_ids[2], 'name', 'Low-2', 'color', '#22c55e'),
                jsonb_build_object('id', opt_ids[3], 'name', 'Low-3', 'color', '#16a34a'),
                jsonb_build_object('id', opt_ids[4], 'name', 'Normal-4', 'color', '#38bdf8'),
                jsonb_build_object('id', opt_ids[5], 'name', 'Normal-5', 'color', '#0ea5e9'),
                jsonb_build_object('id', opt_ids[6], 'name', 'Normal-6', 'color', '#0284c7'),
                jsonb_build_object('id', opt_ids[7], 'name', 'High-7', 'color', '#f59e0b'),
                jsonb_build_object('id', opt_ids[8], 'name', 'High-8', 'color', '#f97316'),
                jsonb_build_object('id', opt_ids[9], 'name', 'Extreme-9', 'color', '#ef4444'),
                jsonb_build_object('id', opt_ids[10], 'name', 'Extreme-10', 'color', '#b91c1c')
            ));
        UPDATE issue_property SET type = 'select', config = cfg, updated_at = now() WHERE id = r.id;
        n_opts := 10;
        UPDATE issue SET properties = jsonb_set(
                properties, ARRAY[r.id::text],
                to_jsonb((opt_ids[(properties ->> r.id::text)::int])::text), true),
            revision = revision + 1, updated_at = now()
            WHERE workspace_id = r.workspace_id
              AND properties ? r.id::text
              AND (properties ->> r.id::text) ~ '^([1-9]|10)$'
              AND (properties ->> r.id::text)::int BETWEEN 1 AND n_opts;
    END LOOP;
END $$;
