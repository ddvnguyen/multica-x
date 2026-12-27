-- M-1208: batched Orchestrator wake (single-event coalescing).
CREATE TABLE IF NOT EXISTS mmx_orchestrator_config (
    workspace_id UUID PRIMARY KEY,
    orchestrator_agent_id UUID NOT NULL,
    default_urgency TEXT NOT NULL DEFAULT 'next_tick'
        CHECK (default_urgency IN ('next_tick','now')),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE IF NOT EXISTS mmx_orchestrator_wake_state (
    workspace_id UUID PRIMARY KEY,
    active_queued_task_id UUID,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE IF NOT EXISTS mmx_orchestrator_wake_batch (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    workspace_id UUID NOT NULL,
    issue_id UUID NOT NULL,
    kind TEXT NOT NULL CHECK (kind IN ('check_condition','handoff','blocked','urgent')),
    condition TEXT NOT NULL,
    target_agent_id UUID,
    timeout_min INT NOT NULL DEFAULT 60,
    urgency TEXT NOT NULL DEFAULT 'next_tick' CHECK (urgency IN ('next_tick','now')),
    note TEXT NOT NULL DEFAULT '',
    status TEXT NOT NULL DEFAULT 'pending' CHECK (status IN ('pending','delivering','acked','deferred','escalated')),
    coalesce_count INT NOT NULL DEFAULT 1,
    delivery_id UUID,
    source_agent_id UUID,
    source_task_id UUID,
    next_eligible_at TIMESTAMPTZ,
    defer_reason TEXT,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE UNIQUE INDEX IF NOT EXISTS mmx_orchestrator_wake_batch_dedupe_idx
    ON mmx_orchestrator_wake_batch (workspace_id, issue_id, condition)
    WHERE status IN ('pending','delivering');

CREATE TABLE IF NOT EXISTS mmx_orchestrator_wake_delivery (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    workspace_id UUID NOT NULL,
    task_id UUID NOT NULL,
    channel TEXT NOT NULL CHECK (channel IN ('task_prompt','supplement')),
    status TEXT NOT NULL DEFAULT 'pending' CHECK (status IN ('pending','delivering','delivered','failed')),
    payload_text TEXT NOT NULL,
    item_ids UUID[] NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    delivered_at TIMESTAMPTZ,
    failure_reason TEXT
);

CREATE INDEX IF NOT EXISTS mmx_orchestrator_wake_delivery_task_idx
    ON mmx_orchestrator_wake_delivery (task_id, status) WHERE status = 'pending';
