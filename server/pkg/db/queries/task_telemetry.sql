-- name: InsertTaskTelemetry :exec
INSERT INTO task_telemetry (task_id, runtime, model, input_tokens, output_tokens, cache_read_tokens, cache_write_tokens, total_tokens, cost_usd_ticks, duration_ms, session_id)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11);

-- name: ListTaskTelemetry :many
SELECT * FROM task_telemetry
WHERE task_id = $1
ORDER BY created_at ASC;

-- name: GetTaskTelemetrySummary :one
SELECT
    COUNT(*) AS execution_count,
    COALESCE(SUM(input_tokens), 0) AS total_input_tokens,
    COALESCE(SUM(output_tokens), 0) AS total_output_tokens,
    COALESCE(SUM(cache_read_tokens), 0) AS total_cache_read_tokens,
    COALESCE(SUM(cache_write_tokens), 0) AS total_cache_write_tokens,
    COALESCE(SUM(total_tokens), 0) AS total_tokens,
    COALESCE(SUM(duration_ms), 0) AS total_duration_ms
FROM task_telemetry
WHERE task_id = $1;