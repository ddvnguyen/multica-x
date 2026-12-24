-- S1 (M-1135): a custom runtime profile may be a copy of a source profile in
-- another workspace on the same machine. source_profile_id is NULL for an
-- original profile and points at the source profile for a copy. is_shared_copy
-- marks profiles that were created as shared copies (or detached from a
-- source); detached copies keep the marker so they never act as a source.
ALTER TABLE runtime_profile
    ADD COLUMN IF NOT EXISTS source_profile_id UUID,
    ADD COLUMN IF NOT EXISTS is_shared_copy BOOLEAN NOT NULL DEFAULT FALSE;
