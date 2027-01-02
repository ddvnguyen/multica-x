ALTER TABLE model_tier_role
    DROP CONSTRAINT IF EXISTS model_tier_role_min_difficulty_check;

UPDATE model_tier_role SET min_difficulty = 1 WHERE min_difficulty = 0;

ALTER TABLE model_tier_role
    ALTER COLUMN min_difficulty SET DEFAULT 1;

ALTER TABLE model_tier_role
    ADD CONSTRAINT model_tier_role_min_difficulty_check
    CHECK (min_difficulty BETWEEN 1 AND 5);
