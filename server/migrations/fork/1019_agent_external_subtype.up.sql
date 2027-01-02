-- M-1384 (M-1378 S2): allow subtype = 'external' on agent for cloud
-- identities (e.g. Claude (Cloud), Gemini (Cloud), Stitch Loop) that hold
-- mag_ API tokens for author attribution without a local daemon runtime.
--
-- Existing constraints remain in force:
--   - agent_implements_role_check (915): subtype = 'agent' OR implements_role_id IS NULL
--   - agent_tier_role_check (926): tier_role IS NULL OR slug format
--     (application also enforces tier_role IS NULL on subtype = 'external').
-- Add an explicit check that external agents never carry tier_role.
ALTER TABLE agent DROP CONSTRAINT IF EXISTS agent_subtype_check;
ALTER TABLE agent
    ADD CONSTRAINT agent_subtype_check
    CHECK (subtype IN ('agent', 'role', 'external'));

DO $$
BEGIN
    IF NOT EXISTS (
        SELECT 1 FROM pg_constraint
        WHERE conrelid = 'agent'::regclass AND conname = 'agent_external_tier_role_check'
    ) THEN
        ALTER TABLE agent
            ADD CONSTRAINT agent_external_tier_role_check
            CHECK (subtype <> 'external' OR tier_role IS NULL);
    END IF;
END $$;
