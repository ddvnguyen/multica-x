-- Rollback for M-800: remove custom_args column from model_tier
ALTER TABLE model_tier
    DROP COLUMN IF EXISTS custom_args;