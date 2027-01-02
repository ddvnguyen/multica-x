-- M-1384 (M-1378 S2) rollback. Refuse to narrow agent_subtype_check while any
-- external cloud identity rows exist; export or delete them first.
DO $$
DECLARE
    live_rows BIGINT;
BEGIN
    SELECT count(*) INTO live_rows
    FROM agent
    WHERE subtype = 'external';
    IF live_rows > 0 THEN
        RAISE EXCEPTION
            'M-1384 down aborted: % agent row(s) still use subtype=external; remove or export them first',
            live_rows;
    END IF;
END $$;

ALTER TABLE agent DROP CONSTRAINT IF EXISTS agent_external_tier_role_check;
ALTER TABLE agent DROP CONSTRAINT IF EXISTS agent_subtype_check;
ALTER TABLE agent
    ADD CONSTRAINT agent_subtype_check
    CHECK (subtype IN ('agent', 'role'));
