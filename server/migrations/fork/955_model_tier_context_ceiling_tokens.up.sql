-- M-1008: explicit per-tier session context ceiling. NULL means "not set":
-- the claim-time resolution falls through to the runtime policy, then the
-- model/catalog default. A configured value (including a genuine 280000) is
-- honored exactly; there is no sentinel. No foreign keys (repo rule).
ALTER TABLE model_tier
    ADD COLUMN IF NOT EXISTS context_ceiling_tokens INTEGER;

DO $$
BEGIN
    IF NOT EXISTS (
        SELECT 1 FROM pg_constraint WHERE conname = 'model_tier_context_ceiling_tokens_check'
    ) THEN
        ALTER TABLE model_tier
            ADD CONSTRAINT model_tier_context_ceiling_tokens_check
            CHECK (context_ceiling_tokens IS NULL
                OR (context_ceiling_tokens >= 1024 AND context_ceiling_tokens <= 10000000));
    END IF;
END $$;
