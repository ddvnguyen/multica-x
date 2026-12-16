-- M-833: Owner presence state for the return digest. One row per workspace:
-- the last observed presence state, when it began, and when the last digest
-- was emitted. Stored state is updated only after a successful moct-be
-- presence read, so an outage cannot fabricate a transition.
CREATE TABLE owner_presence_state (
    workspace_id UUID PRIMARY KEY,
    last_state TEXT NOT NULL CHECK (last_state IN ('online', 'offline', 'unknown')),
    last_state_since TIMESTAMPTZ NOT NULL DEFAULT now(),
    last_digest_at TIMESTAMPTZ
);
