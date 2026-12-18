-- M-940 S3: long-lived agent tokens (mag_) for automation.
-- One row per minted token. The token itself is never stored — only its
-- SHA-256 hash — so a database leak does not expose usable credentials.
-- Human-only routes refuse mag_ credentials (RequireHumanActor /
-- isMachineCredentialActor); expiry and revocation are enforced in
-- middleware.Auth. No foreign keys: tokens outlive the task/run records
-- of the run that minted them, exactly like personal_access_token.
-- Indexes created separately in migrations 967-969 for CONCURRENTLY safety.
CREATE TABLE IF NOT EXISTS agent_token (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    workspace_id UUID NOT NULL,
    agent_id UUID NOT NULL,
    user_id UUID NOT NULL,
    name TEXT NOT NULL,
    token_hash TEXT NOT NULL UNIQUE,
    token_prefix TEXT NOT NULL,
    expires_at TIMESTAMPTZ NOT NULL,
    revoked BOOLEAN NOT NULL DEFAULT FALSE,
    last_used_at TIMESTAMPTZ,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- Indexes are built in their own single-statement CONCURRENTLY migrations
-- (967-969), so this file stays table DDL only.
