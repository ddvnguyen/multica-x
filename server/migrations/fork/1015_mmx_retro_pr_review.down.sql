-- M-1280 stage 3: revert PR review retro events.
-- Drop any rows written by the PR-review hook first, otherwise the old CHECK
-- constraint (owner_done/owner_reopen only) is violated on re-add.
DELETE FROM mmx_retro_event WHERE kind LIKE 'pr_%';
ALTER TABLE mmx_retro_event
    DROP CONSTRAINT IF EXISTS mmx_retro_event_kind_check;
ALTER TABLE mmx_retro_event
    ADD CONSTRAINT mmx_retro_event_kind_check
    CHECK (kind IN ('owner_done', 'owner_reopen'));