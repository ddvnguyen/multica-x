-- M-788 S1: report-issue tracer columns on the existing feedback table.
-- Additive only: all columns nullable/defaulted so legacy rows stay valid.
-- screenshot_path / purge_after are written by S2; S1 leaves them NULL.
ALTER TABLE feedback
    ADD COLUMN type TEXT,
    ADD COLUMN severity TEXT,
    ADD COLUMN status TEXT NOT NULL DEFAULT 'new',
    ADD COLUMN issue_id UUID REFERENCES issue(id) ON DELETE SET NULL,
    ADD COLUMN triaged_at TIMESTAMPTZ,
    ADD COLUMN screenshot_path TEXT,
    ADD COLUMN purge_after TIMESTAMPTZ;

ALTER TABLE feedback
    ADD CONSTRAINT feedback_type_known CHECK (type IS NULL OR type IN ('mmx', 'workflow', 'mcp', 'other'));

ALTER TABLE feedback
    ADD CONSTRAINT feedback_severity_known CHECK (severity IS NULL OR severity IN ('low', 'medium', 'high', 'critical'));

ALTER TABLE feedback
    ADD CONSTRAINT feedback_status_known CHECK (status IN ('new', 'triaged', 'dismissed'));

CREATE INDEX IF NOT EXISTS idx_feedback_issue ON feedback(issue_id) WHERE issue_id IS NOT NULL;
