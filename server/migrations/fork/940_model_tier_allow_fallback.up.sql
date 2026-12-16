-- M-838: a tier flagged allow_fallback is the timed safety net for a parked
-- auto-resolved task. When no normal auto tier can take the task within the
-- bounded park window (default 10 minutes), the restamp sweep may use the
-- first enabled allow_fallback tier in the workspace that has a free slot —
-- including a manual_only tier, which normal auto resolution never picks.
-- Default FALSE: opt-in only, so an existing tier's routing does not change.
ALTER TABLE model_tier
    ADD COLUMN IF NOT EXISTS allow_fallback BOOLEAN NOT NULL DEFAULT FALSE;
