DROP INDEX IF EXISTS idx_mmx_run_score_failure_workspace;
DROP TABLE IF EXISTS mmx_run_score_failure;
DROP INDEX IF EXISTS idx_mmx_retro_event_workspace;
DROP INDEX IF EXISTS idx_mmx_retro_event_issue;
DROP TABLE IF EXISTS mmx_retro_event;

ALTER TABLE mmx_run_score
    DROP COLUMN IF EXISTS l5_tokens,
    DROP COLUMN IF EXISTS mcp_servers_attached,
    DROP COLUMN IF EXISTS skills_injected_names;
