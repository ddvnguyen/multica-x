-- M-1008: drop the explicit per-tier session context ceiling.
ALTER TABLE model_tier DROP CONSTRAINT IF EXISTS model_tier_context_ceiling_tokens_check;
ALTER TABLE model_tier DROP COLUMN IF EXISTS context_ceiling_tokens;
