-- S2 (M-1135): machine-wide concurrency cap shared by the same owner's
-- runtime instances across workspaces (same owner_id + daemon_id + runtime_key).
CREATE TABLE IF NOT EXISTS machine_runtime_limit (
    owner_id TEXT NOT NULL,
    daemon_id TEXT NOT NULL,
    runtime_key TEXT NOT NULL,
    max_concurrent INTEGER NOT NULL CHECK (max_concurrent >= 1),
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (owner_id, daemon_id, runtime_key)
);
