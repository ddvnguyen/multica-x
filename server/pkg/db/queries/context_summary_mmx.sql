-- name: GetMmxContextSummary :one
SELECT id, workspace_id, scope_type, scope_id, summary_md, watermark_item_id, watermark_at, source_count, model, created_at, updated_at
FROM mmx_context_summary
WHERE workspace_id = $1 AND scope_type = $2 AND scope_id = $3;

-- name: UpsertMmxContextSummary :one
INSERT INTO mmx_context_summary (workspace_id, scope_type, scope_id, summary_md, watermark_item_id, watermark_at, source_count, model)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
ON CONFLICT (workspace_id, scope_type, scope_id) DO UPDATE SET
    summary_md = EXCLUDED.summary_md,
    watermark_item_id = EXCLUDED.watermark_item_id,
    watermark_at = EXCLUDED.watermark_at,
    source_count = EXCLUDED.source_count,
    model = EXCLUDED.model,
    updated_at = now()
RETURNING id, workspace_id, scope_type, scope_id, summary_md, watermark_item_id, watermark_at, source_count, model, created_at, updated_at;

-- name: DeleteMmxContextSummary :exec
DELETE FROM mmx_context_summary
WHERE workspace_id = $1 AND scope_type = $2 AND scope_id = $3;

-- name: ListStaleIssueSummaryCandidates :many
WITH issues AS (
    SELECT i.id, i.workspace_id, i.updated_at
    FROM issue i
    WHERE i.workspace_id = sqlc.arg(workspace_id)::uuid
      AND i.status NOT IN ('done', 'cancelled')
      AND i.updated_at >= now() - (sqlc.arg(active_hours)::int * interval '1 hour')
), summaries AS (
    SELECT s.scope_id, s.watermark_at
    FROM mmx_context_summary s
    WHERE s.workspace_id = sqlc.arg(workspace_id)::uuid
      AND s.scope_type = 'issue'
), comment_stats AS (
    SELECT c.issue_id,
           count(*)::bigint AS total_comments,
           count(*) FILTER (WHERE s.watermark_at IS NULL OR c.created_at > s.watermark_at)::bigint AS new_comments,
           COALESCE(sum(length(c.content)) FILTER (WHERE s.watermark_at IS NULL OR c.created_at > s.watermark_at), 0)::bigint AS new_chars
    FROM comment c
    LEFT JOIN summaries s ON s.scope_id = c.issue_id
    GROUP BY c.issue_id
)
SELECT i.id AS issue_id,
       COALESCE(cs.total_comments, 0)::bigint AS total_comments,
       COALESCE(cs.new_comments, 0)::bigint AS new_comments,
       COALESCE(cs.new_chars, 0)::bigint AS new_chars
FROM issues i
LEFT JOIN comment_stats cs ON cs.issue_id = i.id
LEFT JOIN summaries s ON s.scope_id = i.id
WHERE
    (s.scope_id IS NULL AND COALESCE(cs.total_comments, 0) >= sqlc.arg(min_comments)::int)
    OR (COALESCE(cs.new_comments, 0) >= sqlc.arg(min_comments)::int)
    OR (COALESCE(cs.new_chars, 0) >= sqlc.arg(min_chars)::int)
ORDER BY i.updated_at DESC
LIMIT sqlc.arg(limit_count)::int;

-- name: CountCommentsSinceWatermark :one
SELECT count(*)::bigint
FROM comment
WHERE issue_id = $1 AND workspace_id = $2 AND created_at > $3;
