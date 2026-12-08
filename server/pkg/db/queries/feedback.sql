-- name: CreateFeedback :one
INSERT INTO feedback (user_id, workspace_id, message, metadata, type, severity)
VALUES ($1, sqlc.narg(workspace_id), $2, $3, sqlc.narg('type'), sqlc.narg('severity'))
RETURNING *;

-- name: CreateFeedbackWithScreenshot :one
-- M-789 S2: report-issue screenshot. Same as CreateFeedback plus the stored
-- object path and the retention deadline (created+60d, or triaged_at+3d once
-- the linked card leaves triage).
INSERT INTO feedback (user_id, workspace_id, message, metadata, type, severity, screenshot_path, purge_after)
VALUES ($1, sqlc.narg(workspace_id), $2, $3, sqlc.narg('type'), sqlc.narg('severity'), sqlc.narg('screenshot_path'), sqlc.narg('purge_after'))
RETURNING *;

-- name: GetFeedback :one
-- M-789 S2: load one report for the auth-gated screenshot read.
SELECT * FROM feedback WHERE id = $1 LIMIT 1;

-- name: ListExpiredFeedbackScreenshots :many
-- M-789 S2: retention sweeper batch. Only rows whose file is still on disk.
SELECT id, screenshot_path FROM feedback
WHERE purge_after IS NOT NULL AND purge_after <= now() AND screenshot_path IS NOT NULL
ORDER BY purge_after ASC
LIMIT $1;

-- name: ClearFeedbackScreenshot :exec
-- M-789 S2: file deleted (or already gone); null the path, keep the text row.
UPDATE feedback SET screenshot_path = NULL WHERE id = $1;

-- name: GetFeedbackByIssue :one
SELECT * FROM feedback WHERE issue_id = $1 LIMIT 1;

-- name: MarkFeedbackTriaged :one
-- M-789 S2: leaving triage shortens screenshot retention to triaged_at+3d
-- (was created+60d). Text row and triage link are untouched.
UPDATE feedback SET status = 'triaged', triaged_at = now(),
    purge_after = CASE WHEN screenshot_path IS NOT NULL THEN now() + interval '3 days' ELSE purge_after END
WHERE issue_id = $1 AND status = 'new'
RETURNING *;

-- name: LinkFeedbackIssue :one
UPDATE feedback SET issue_id = $2 WHERE id = $1
RETURNING *;

-- name: CountRecentFeedbackByUser :one
SELECT count(*) FROM feedback
WHERE user_id = $1 AND created_at > now() - interval '1 hour';
