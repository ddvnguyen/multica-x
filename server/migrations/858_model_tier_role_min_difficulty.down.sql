ALTER TABLE model_tier_role
    DROP CONSTRAINT IF EXISTS model_tier_role_min_difficulty_check;

ALTER TABLE model_tier_role
    DROP COLUMN IF EXISTS min_difficulty;
