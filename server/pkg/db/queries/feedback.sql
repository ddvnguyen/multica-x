-- name: CreateFeedback :one
INSERT INTO feedback (user_id, workspace_id, message, metadata, type, severity)
VALUES ($1, sqlc.narg(workspace_id), $2, $3, sqlc.narg('type'), sqlc.narg('severity'))
RETURNING *;

-- name: GetFeedbackByIssue :one
SELECT * FROM feedback WHERE issue_id = $1 LIMIT 1;

-- name: MarkFeedbackTriaged :one
UPDATE feedback SET status = 'triaged', triaged_at = now()
WHERE issue_id = $1 AND status = 'new'
RETURNING *;

-- name: LinkFeedbackIssue :one
UPDATE feedback SET issue_id = $2 WHERE id = $1
RETURNING *;

-- name: CountRecentFeedbackByUser :one
SELECT count(*) FROM feedback
WHERE user_id = $1 AND created_at > now() - interval '1 hour';
