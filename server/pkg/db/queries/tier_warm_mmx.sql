-- M-897: move a still-queued tier-stamped row onto a freshly resolved tier.
-- The CAS keeps this a pure capacity move: only a queued row still sitting on
-- the expected runtime moves, so a concurrent claim (dispatched) or restamp
-- wins and this is a no-op for it (0 rows, pgx.ErrNoRows). tier_parked is
-- already FALSE on these rows; setting it again keeps the write idempotent
-- with RestampQueuedTierTask.
-- name: MoveQueuedTierTask :one
UPDATE agent_task_queue
SET runtime_id = @runtime_id,
    model_override = @model_override,
    thinking_level_override = @thinking_level_override,
    service_tier_override = @service_tier_override,
    tier_id = @tier_id,
    tier_member_id = @tier_member_id,
    tier_quality_fallback = @tier_quality_fallback,
    tier_quality_unverified = @tier_quality_unverified,
    context = CASE
        WHEN COALESCE(@preset_fallback_reason::text, '') = ''
        THEN COALESCE(context, '{}'::jsonb) - 'preset_fallback_reason'
        ELSE COALESCE(context, '{}'::jsonb) || jsonb_build_object('preset_fallback_reason', @preset_fallback_reason::text)
    END,
    tier_parked = FALSE,
    -- M-958/M-955: warm flags follow the fresh resolution. A move off the
    -- cached member gives up the warm session (resolver reports false/NULL, so
    -- the claim fence falls back to plain provider_slots), but a re-resolve
    -- that lands on another member holding a live session keeps its warm burst.
    is_warm_resume = COALESCE(@is_warm_resume::boolean, FALSE),
    warm_wait_until = @warm_wait_until::timestamptz
WHERE id = @id
  AND status = 'queued'
  AND runtime_id = @old_runtime_id
RETURNING *;

-- M-955: refresh the warm flags of a still-queued stamped row whose stale
-- re-resolve landed back on the same tier+member. The stamp itself does not
-- move; only is_warm_resume / warm_wait_until are rewritten so an expired or
-- newly-matched warm session is reflected at claim time. CAS on the stamped
-- member keeps a concurrent claim or move winning (0 rows, pgx.ErrNoRows).
-- name: RefreshQueuedTierTaskWarm :one
UPDATE agent_task_queue
SET is_warm_resume = COALESCE(@is_warm_resume::boolean, FALSE),
    warm_wait_until = @warm_wait_until::timestamptz
WHERE id = @id
  AND status = 'queued'
  AND runtime_id = @runtime_id
RETURNING *;
