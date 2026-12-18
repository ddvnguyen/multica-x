DROP TABLE IF EXISTS owner_presence_state;
-- The obsolete foreign key constraint would have prevented the explicit
-- teardown DELETE in DeleteWorkspaceLeafData from running at all; it is
-- removed here so the down migration does not try to drop a nonexistent FK.
-- (The real teardown path is the explicit DELETE, not a FK cascade.)
