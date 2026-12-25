-- S3 (M-1135): a tier copied from a source workspace carries source_tier_id.
-- NULL for an original tier. A copy is read-only while the source row exists.
ALTER TABLE model_tier
    ADD COLUMN IF NOT EXISTS source_tier_id UUID;
