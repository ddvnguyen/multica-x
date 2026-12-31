ALTER TABLE mmx_retro_event
    DROP CONSTRAINT IF EXISTS mmx_retro_event_kind_check;
ALTER TABLE mmx_retro_event
    ADD CONSTRAINT mmx_retro_event_kind_check
    CHECK (kind IN ('owner_done', 'owner_reopen'));
