-- name: CreateTaskStepTelemetry :one
-- seq is assigned server-side as COALESCE(MAX(seq), 0) + 1 in the same
-- statement: the daemon restarts step_index from 0 on a cold retry, so a
-- client-supplied sequence would collide with rows from the earlier attempt.
INSERT INTO task_step_telemetry (task_id, seq, step_index, event_kind, model, input_tokens, output_tokens, cache_read_tokens, cache_write_tokens, context_tokens, duration_ms, metadata)
VALUES ($1, (SELECT COALESCE(MAX(seq), 0) + 1 FROM task_step_telemetry WHERE task_id = $1), $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)
RETURNING *;

-- name: ListTaskStepTelemetry :many
SELECT * FROM task_step_telemetry
WHERE task_id = $1
ORDER BY seq ASC;
