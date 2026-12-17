-- M-958: Revert resume_concurrency column.
ALTER TABLE model_tier_member DROP COLUMN IF EXISTS resume_concurrency;
