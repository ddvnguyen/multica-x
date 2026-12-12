-- M-887: consecutive silent-stop strikes per tier member.
--
-- An idle_watchdog failure with zero tool calls and zero output is a wasted
-- run: the provider accepted the task and then went silent (the observed
-- opencode-go 429 hidden by the ACP transport). Cooling the member for the flat
-- provider default re-offered the same dead member minutes later. The strike
-- count lets the fail path double the window on each repeat (30m, 1h, 2h …)
-- up to the 6h ceiling, and a successful run on the member resets it.
ALTER TABLE model_tier_member
    ADD COLUMN IF NOT EXISTS idle_watchdog_strikes INTEGER NOT NULL DEFAULT 0;
