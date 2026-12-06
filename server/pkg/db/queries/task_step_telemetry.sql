-- name: CreateTaskStepTelemetry :one
INSERT INTO task_step_telemetry (id, task_id, seq, step_index, event_kind, model, input_tokens, output_tokens, cache_read_tokens, cache_write_tokens, context_tokens, duration_ms, metadata)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13)
RETURNING *;

-- name: ListTaskStepTelemetry :many
SELECT * FROM task_step_telemetry
WHERE task_id = $1
ORDER BY seq ASC;