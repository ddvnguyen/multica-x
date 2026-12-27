-- name: CreateFeedback :one
-- Takes the workspace write fence (see LockWorkspaceForDelete) without making
-- it a condition: feedback outlives its workspace, which teardown detaches
-- (DeleteWorkspaceAdministration), so feedback naming a workspace that is gone
-- is kept with no workspace, as if it had been written just before.
INSERT INTO feedback (user_id, workspace_id, message, metadata, type, severity)
VALUES (
    $1,
    (SELECT workspace.id FROM workspace WHERE workspace.id = sqlc.narg(workspace_id) FOR KEY SHARE),
    $2, $3, sqlc.narg('type'), sqlc.narg('severity')
)
RETURNING *;

-- name: CreateFeedbackWithScreenshot :one
-- M-789 S2: report-issue screenshot. Same as CreateFeedback plus the stored
-- object path and the retention deadline (created+60d, or triaged_at+3d once
-- the linked card leaves triage).
INSERT INTO feedback (user_id, workspace_id, message, metadata, type, severity, screenshot_path, purge_after)
VALUES (
    $1,
    (SELECT workspace.id FROM workspace WHERE workspace.id = sqlc.narg(workspace_id) FOR KEY SHARE),
    $2, $3, sqlc.narg('type'), sqlc.narg('severity'), sqlc.narg('screenshot_path'), sqlc.narg('purge_after')
)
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

-- name: ListFeedback :many
-- M-844: workspace-scoped report queue. Filters are all optional (NULL = no
-- filter). Joins the linked issue for identifier/status/assignee and exposes
-- has_screenshot implicitly via screenshot_path.
SELECT f.id, f.user_id, f.workspace_id, f.message, f.metadata, f.created_at,
       f.type, f.severity, f.status, f.issue_id, f.triaged_at, f.screenshot_path, f.purge_after,
       (SELECT w.issue_prefix FROM workspace w WHERE w.id = i.workspace_id) || '-' || i.number AS issue_identifier,
       i.status     AS issue_status,
       i.assignee_id   AS issue_assignee_id,
       i.assignee_type AS issue_assignee_type,
       COALESCE((SELECT w.slug FROM workspace w WHERE w.id = i.workspace_id), '') AS issue_workspace_slug
FROM feedback f
LEFT JOIN issue i ON i.id = f.issue_id
WHERE f.workspace_id = sqlc.narg('workspace_id')::uuid
  AND (sqlc.narg('status')::text IS NULL OR f.status = sqlc.narg('status')::text)
  AND (sqlc.narg('type')::text IS NULL OR f.type = sqlc.narg('type')::text)
  AND (sqlc.narg('severity')::text IS NULL OR f.severity = sqlc.narg('severity')::text)
  AND (sqlc.narg('linked')::bool IS NULL OR (sqlc.narg('linked')::bool = true AND f.issue_id IS NOT NULL) OR (sqlc.narg('linked')::bool = false AND f.issue_id IS NULL))
  AND (sqlc.narg('user_id')::uuid IS NULL OR f.user_id = sqlc.narg('user_id')::uuid)
  AND (sqlc.narg('cursor_created_at')::timestamptz IS NULL
       OR (f.created_at, f.id) < (sqlc.narg('cursor_created_at')::timestamptz, sqlc.narg('cursor_id')::uuid))
ORDER BY f.created_at DESC, f.id DESC
LIMIT sqlc.arg('limit');

-- name: UpdateFeedbackStatus :one
-- M-844: explicit status transition from the queue API (dismiss / mark_triaged).
UPDATE feedback
SET status = sqlc.arg('status'),
    triaged_at = CASE WHEN sqlc.arg('status') IN ('triaged', 'dismissed') THEN now() ELSE triaged_at END,
    purge_after = CASE WHEN screenshot_path IS NOT NULL AND sqlc.arg('status') IN ('triaged', 'dismissed')
                      THEN now() + interval '3 days' ELSE purge_after END
WHERE id = sqlc.arg('id') AND status = 'new'
RETURNING *;

-- name: MarkFeedbackDismissed :one
-- M-843/M-844: lifecycle sync when a feedback-linked card enters `cancelled`.
UPDATE feedback SET status = 'dismissed', triaged_at = now(),
    purge_after = CASE WHEN screenshot_path IS NOT NULL THEN now() + interval '3 days' ELSE purge_after END
WHERE issue_id = $1 AND status = 'new'
RETURNING *;
