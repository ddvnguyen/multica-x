-- M-800: per-tier custom_args for agy codemode.
-- Add custom_args column to model_tier table to allow tier-specific CLI arguments
-- that merge into the agent's custom_args at task launch time. This enables
-- provider-specific flags like --agent codemode for Antigravity tiers without
-- affecting other providers.
ALTER TABLE model_tier
    ADD COLUMN custom_args JSONB NOT NULL DEFAULT '[]'::jsonb;