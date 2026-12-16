-- M-914: consecutive-strike counter for unparsed quota/rate-limit refusals.
--
-- An idle_watchdog silence already doubles its cooldown per strike
-- (idle_watchdog_strikes, M-887). A provider_quota_limit /
-- provider_capacity_or_rate_limit refusal whose message names no parsable
-- reset fell back to the flat 15-minute default forever, so the same dead
-- member was re-picked every 15 minutes. The fail path now sizes that window
-- from this counter (15m → 30m → 1h → 2h → 6h), and a completed run on the
-- member resets the streak, exactly like the idle-watchdog counter.
ALTER TABLE model_tier_member
    ADD COLUMN IF NOT EXISTS quota_strikes INTEGER NOT NULL DEFAULT 0;
