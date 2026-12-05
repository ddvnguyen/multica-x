ALTER TABLE agent
    DROP COLUMN IF EXISTS allow_human_triggered_admin,
    DROP COLUMN IF EXISTS allow_cross_workspace;
