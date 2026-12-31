DROP TABLE IF EXISTS mmx_retro_event;
DROP TABLE IF EXISTS mmx_run_score_failure;
DELETE FROM mmx_task_intake WHERE complexity_tier IS NULL;
ALTER TABLE mmx_task_intake
    ALTER COLUMN complexity_tier SET NOT NULL;
