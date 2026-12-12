-- M-902 down: reverse exactly what the up migration did (defs carrying the
-- m902_number_to_select marker), mapping select option IDs back to their
-- 1-based numeric positions, then dropping owner_quote.
DO $$
DECLARE
    r RECORD;
    opt jsonb;
    idx int;
BEGIN
    FOR r IN SELECT id, workspace_id, config FROM issue_property
              WHERE archived_at IS NULL AND type = 'select'
                AND lower(name) IN ('important_level', 'complexity')
                AND (config ? 'm902_number_to_select')
    LOOP
        idx := 0;
        FOR opt IN SELECT * FROM jsonb_array_elements(r.config -> 'options')
        LOOP
            idx := idx + 1;
            UPDATE issue SET properties = jsonb_set(
                    properties, ARRAY[r.id::text], to_jsonb(idx), true),
                revision = revision + 1, updated_at = now()
                WHERE workspace_id = r.workspace_id
                  AND (properties ->> r.id::text) = (opt ->> 'id');
        END LOOP;
        -- Values that never matched an option (edited by hand mid-flight) fall
        -- back to 1 rather than keeping a dangling option-ID string on a
        -- number def.
        UPDATE issue SET properties = jsonb_set(
                properties, ARRAY[r.id::text], to_jsonb(1), true),
            revision = revision + 1, updated_at = now()
            WHERE workspace_id = r.workspace_id
              AND properties ? r.id::text
              AND jsonb_typeof(properties -> r.id::text) = 'string';
        UPDATE issue_property SET type = 'number', config = '{}'::jsonb, updated_at = now()
            WHERE id = r.id;
    END LOOP;
END $$;

ALTER TABLE issue_decision_record DROP COLUMN IF EXISTS owner_quote;
