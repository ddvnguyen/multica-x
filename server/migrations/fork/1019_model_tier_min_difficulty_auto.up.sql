-- M-1330: min_difficulty defaults to 0 (Auto). 0 lets the resolver derive the
-- effective difficulty floor from the tier's quality score and cost band;
-- explicit 1..5 stays a manual Owner override. Every existing row at 1 was the
-- forced M-888 default, so backfill 1 -> 0.
ALTER TABLE model_tier_role
    DROP CONSTRAINT IF EXISTS model_tier_role_min_difficulty_check;

ALTER TABLE model_tier_role
    ALTER COLUMN min_difficulty SET DEFAULT 0;

ALTER TABLE model_tier_role
    ADD CONSTRAINT model_tier_role_min_difficulty_check
    CHECK (min_difficulty BETWEEN 0 AND 5);

UPDATE model_tier_role SET min_difficulty = 0 WHERE min_difficulty = 1;
