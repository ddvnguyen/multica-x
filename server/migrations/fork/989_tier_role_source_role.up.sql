-- S3 (M-1135): a tier role copied from a source workspace carries
-- source_role_id. NULL for an original role. A copy is read-only while the
-- source row exists.
ALTER TABLE tier_role
    ADD COLUMN IF NOT EXISTS source_role_id UUID;
