-- M-916 S5: fork-owned record of which ephemeral daemon instance claimed a
-- task. Generational blue-green (<gen+1> registering on the shared runtime
-- while <gen> still runs) passes the still-alive instance ids to
-- recover-orphans so it never fails tasks a live predecessor is executing.
-- Own-table rule (CLAUDE.md): MMX state lives in MMX-owned tables, not in a
-- new column on upstream agent_task_queue. Tasks claimed before this table
-- (or by daemons that do not stamp it) have no row and keep legacy behaviour.
CREATE TABLE IF NOT EXISTS mmx_agent_task_instance (
    task_id UUID PRIMARY KEY,
    instance_id UUID NOT NULL,
    runtime_id UUID NOT NULL,
    claimed_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
-- The (runtime_id, instance_id) lookup index lives in 971: a CREATE INDEX
-- CONCURRENTLY cannot run inside the migrator's transaction, so repo rule
-- puts it in its own single-statement migration file.
