-- M-958: Add resume_concurrency to model_tier_member for warm-session burst slots.
-- Default 0 preserves existing behavior for single-session agents like Freebuff.
ALTER TABLE model_tier_member ADD COLUMN IF NOT EXISTS resume_concurrency INTEGER NOT NULL DEFAULT 0 CHECK (resume_concurrency >= 0);
