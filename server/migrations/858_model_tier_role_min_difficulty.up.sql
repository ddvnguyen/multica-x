-- M-888: quality x difficulty routing. A tier is auto-pickable only when the
-- task's computed difficulty (1..5, max of important_level and complexity) is
-- at or above this per-role threshold. Default 1 keeps today's behaviour for
-- every tier nobody edits; a high-quality paid tier can set 4-5 so it only
-- auto-picks hard/critical work instead of being all-or-nothing manual_only.
ALTER TABLE model_tier_role
    ADD COLUMN IF NOT EXISTS min_difficulty SMALLINT NOT NULL DEFAULT 1;

DO $$
BEGIN
    IF NOT EXISTS (
        SELECT 1 FROM pg_constraint WHERE conname = 'model_tier_role_min_difficulty_check'
    ) THEN
        ALTER TABLE model_tier_role
            ADD CONSTRAINT model_tier_role_min_difficulty_check
            CHECK (min_difficulty BETWEEN 1 AND 5);
    END IF;
END $$;
