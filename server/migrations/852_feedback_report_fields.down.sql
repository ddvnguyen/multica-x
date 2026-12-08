ALTER TABLE feedback DROP CONSTRAINT IF EXISTS feedback_status_known;
ALTER TABLE feedback DROP CONSTRAINT IF EXISTS feedback_severity_known;
ALTER TABLE feedback DROP CONSTRAINT IF EXISTS feedback_type_known;
DROP INDEX IF EXISTS idx_feedback_issue;
ALTER TABLE feedback
    DROP COLUMN IF EXISTS purge_after,
    DROP COLUMN IF EXISTS screenshot_path,
    DROP COLUMN IF EXISTS triaged_at,
    DROP COLUMN IF EXISTS issue_id,
    DROP COLUMN IF EXISTS status,
    DROP COLUMN IF EXISTS severity,
    DROP COLUMN IF EXISTS type;
