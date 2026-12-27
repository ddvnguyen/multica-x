-- v0.17.4 sync (M-953): the database carries no foreign keys (MUL-11577).
-- DemoteAgentsOnAccountDelete releases both references when an account is
-- deleted, which is what ON DELETE SET NULL did.
ALTER TABLE agent DROP CONSTRAINT IF EXISTS agent_account_id_fkey;
ALTER TABLE agent_task_queue DROP CONSTRAINT IF EXISTS agent_task_queue_account_id_fkey;
