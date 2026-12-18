-- Model tier members (M-481). A tier profile groups ordered members; each
-- member is one (provider, model, runtime, thinking, slots, cooldown) mapping.
-- No FKs per repo rule.

-- name: CreateModelTierMember :one
INSERT INTO model_tier_member (
    tier_id, position, provider, model, thinking_level,
    runtime_id, provider_slots, resume_concurrency, cooldown_until, enabled
) VALUES (
    $1, $2, $3, $4, $5, $6, $7, $8, $9, $10
) RETURNING *;

-- name: GetModelTierMember :one
SELECT * FROM model_tier_member WHERE id = $1;

-- name: GetModelTierMemberInTier :one
SELECT * FROM model_tier_member WHERE id = $1 AND tier_id = $2;

-- name: ListModelTierMembers :many
SELECT * FROM model_tier_member
WHERE tier_id = $1
ORDER BY position ASC, created_at ASC, id ASC;

-- name: ListEnabledModelTierMembersByTier :many
SELECT * FROM model_tier_member
WHERE tier_id = $1 AND enabled = TRUE
ORDER BY position ASC, created_at ASC, id ASC;

-- name: UpdateModelTierMember :one
UPDATE model_tier_member
SET position = $2,
    provider = $3,
    model = $4,
    thinking_level = $5,
    runtime_id = $6,
    provider_slots = $7,
    resume_concurrency = $8,
    cooldown_until = $9,
    enabled = $10,
    updated_at = now()
WHERE id = $1
RETURNING *;

-- name: IncrementModelTierMemberIdleStrikes :one
-- M-887: one more consecutive silent-stop (idle_watchdog, zero tools, zero
-- output) on this member. Returns the new strike count so the caller can size
-- the cooldown window (doubling from 30m up to 6h).
UPDATE model_tier_member
SET idle_watchdog_strikes = idle_watchdog_strikes + 1,
    updated_at = now()
WHERE id = $1
RETURNING idle_watchdog_strikes;

-- name: ResetModelTierMemberIdleStrikes :exec
-- M-887: a run completed on this member, so the silent-stop streak is over.
UPDATE model_tier_member
SET idle_watchdog_strikes = 0,
    updated_at = now()
WHERE id = $1 AND idle_watchdog_strikes <> 0;

-- name: IncrementModelTierMemberQuotaStrikes :one
-- M-914: one more consecutive unparsed quota/rate-limit refusal on this
-- member. Returns the new strike count so the caller can size the cooldown
-- window (15m → 30m → 1h → 2h → 6h).
UPDATE model_tier_member
SET quota_strikes = quota_strikes + 1,
    updated_at = now()
WHERE id = $1
RETURNING quota_strikes;

-- name: ResetModelTierMemberQuotaStrikes :exec
-- M-914: a run completed on this member (or a refusal named a precise reset),
-- so the unparsed-quota streak is over.
UPDATE model_tier_member
SET quota_strikes = 0,
    updated_at = now()
WHERE id = $1 AND quota_strikes <> 0;

-- name: PropagateModelTierMemberCooldown :exec
-- M-914: cool every enabled member sharing one quota pool (runtime_id,
-- model) to the same deadline. Quotas are per upstream key, not per tier
-- row, so a refusal on one tier's member must hold the sibling tier's member
-- off the same model instead of letting the next resolve re-hit it.
UPDATE model_tier_member
SET cooldown_until = $3,
    updated_at = now()
WHERE runtime_id = $1 AND model = $2 AND enabled = TRUE;

-- name: ListCooldownModelTierMembers :many
-- Members currently cooling down after repeated quota refusals (M-832). Bounded
-- to a small set; caller filters by workspace runtimes.
SELECT * FROM model_tier_member
WHERE cooldown_until > now() AND quota_strikes > 0
ORDER BY cooldown_until ASC;

-- name: DeleteModelTierMember :exec
DELETE FROM model_tier_member WHERE id = $1;

-- name: DeleteModelTierMembersByTier :exec
DELETE FROM model_tier_member WHERE tier_id = $1;

-- name: ReorderModelTierMembers :exec
UPDATE model_tier_member m
SET position = o.pos,
    updated_at = now()
FROM (SELECT u.id, (u.ord - 1)::int AS pos
      FROM unnest(@ids::uuid[]) WITH ORDINALITY AS u(id, ord)) o
WHERE m.tier_id = @tier_id AND m.id = o.id;
