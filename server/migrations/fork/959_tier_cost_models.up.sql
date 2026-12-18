-- M-959 (S4): the session cost model and the hour-quota lease ledger.
--
-- cost_model picks how a session on this tier is priced:
--   token_quota  price by token economics, discounted when a warm cache exists
--   hour_quota   one paid 1-hour lease window per (member, model); work inside
--                an open window is marginal-cost zero, so the router packs into
--                the paid hour instead of opening a second lease
--   local_power  price the host's GPU/host power draw (Wh) and its USD cost
--
-- The backfill is the Owner's mapping: a tier that can run local GPU runtimes
-- (quota_kinds contains 'local') is local_power; a Freebuff provider or a
-- Freebuff service_tier is hour_quota (one paid lease per 1-hour window);
-- everything else stays token_quota.
--
-- No foreign keys (repo rule); indexes that must be built CONCURRENTLY live in
-- their own single-statement migration (see 960 below).
ALTER TABLE model_tier
    ADD COLUMN IF NOT EXISTS cost_model TEXT NOT NULL DEFAULT 'token_quota',
    ADD COLUMN IF NOT EXISTS cost_config JSONB NOT NULL DEFAULT '{}'::jsonb;

-- M-959: the 1-hour paid-lease ledger for hour_quota members. One row per
-- (member, model) window; task_count/active_seconds let the resolver price
-- the amortized cost and the utilization of the paid hour.
CREATE TABLE IF NOT EXISTS tier_session_lease (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    workspace_id UUID NOT NULL,
    tier_id UUID NOT NULL,
    tier_member_id UUID NOT NULL,
    runtime_id UUID NOT NULL,
    model TEXT NOT NULL,
    external_session_id TEXT,
    started_at TIMESTAMPTZ NOT NULL,
    expires_at TIMESTAMPTZ NOT NULL,
    credit_cost_usd NUMERIC(12, 6),
    task_count INT NOT NULL DEFAULT 0,
    active_seconds INT NOT NULL DEFAULT 0,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    CONSTRAINT tier_session_lease_window_positive
        CHECK (expires_at > started_at),
    CONSTRAINT tier_session_lease_credit_nonnegative
        CHECK (credit_cost_usd IS NULL OR credit_cost_usd >= 0),
    CONSTRAINT tier_session_lease_task_count_nonnegative
        CHECK (task_count >= 0),
    CONSTRAINT tier_session_lease_active_seconds_nonnegative
        CHECK (active_seconds >= 0)
);

-- Backfill: 'local' quota kinds are power-on-local; Freebuff providers and
-- Freebuff service tiers are hour-quota; every other tier keeps
-- token_quota (the column default). Only rows still at the default are
-- touched, so an explicit editor choice survives a re-run.
UPDATE model_tier
SET cost_model = CASE
    WHEN 'local' = ANY (quota_kinds) THEN 'local_power'
    WHEN lower(provider) = 'freebuff'
        OR lower(coalesce(service_tier, '')) = 'freebuff' THEN 'hour_quota'
    ELSE cost_model
END
WHERE cost_model = 'token_quota'
  AND (
      'local' = ANY (quota_kinds)
      OR lower(provider) = 'freebuff'
      OR lower(coalesce(service_tier, '')) = 'freebuff'
  );