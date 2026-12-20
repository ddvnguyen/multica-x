-- M-1071: skill tiered loading. Per-agent skill load mode. 'preload' skills
-- hydrate into the runtime's native skill dirs; 'deferred' skills stay in the
-- read-only catalog (multica skill catalog list|search|load) and are loaded on
-- demand following the Pi Codemode pattern (constant prompt overhead).
--
-- Own-table rule (CLAUDE.md): MMX state lives in MMX-owned tables, not in a
-- new column on the upstream agent_skill junction table (see 970 for the same
-- rule applied to agent_task_queue). An absent row means the binding has no
-- explicit load mode and defaults to 'preload', preserving legacy behaviour
-- for every skill bound before this table existed.
--
-- Numbered 974 to coordinate after M-1060 (972) / M-1062 (973). NOTE: open
-- PRs #622 (M-982) and #624 (M-1060) also claim 972-974; the merge order must
-- renumber this migration if another lands first.
CREATE TABLE IF NOT EXISTS mmx_agent_skill_load_mode (
    agent_id UUID NOT NULL,
    skill_id UUID NOT NULL,
    load_mode TEXT NOT NULL DEFAULT 'preload'
        CHECK (load_mode IN ('preload', 'deferred')),
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (agent_id, skill_id)
);