-- S4 (M-1135): a linked workspace inherits agents and skills as copies.
-- The source -> target id mapping lives on the link row as JSONB, so unlink and
-- workspace teardown remove it with the link row (no FK/cascade clause).
-- Shape: {"agent":{"<source_id>":"<target_id>"},"skill":{...}}.
ALTER TABLE workspace_config_link
    ADD COLUMN IF NOT EXISTS copies JSONB NOT NULL DEFAULT '{"agent":{},"skill":{}}'::jsonb;
