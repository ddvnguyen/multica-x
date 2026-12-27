-- NOT VALID: rows written without the key may name a deleted account.
ALTER TABLE agent ADD CONSTRAINT agent_account_id_fkey
    FOREIGN KEY (account_id) REFERENCES workspace_account(id) ON DELETE SET NULL NOT VALID;
ALTER TABLE agent_task_queue ADD CONSTRAINT agent_task_queue_account_id_fkey
    FOREIGN KEY (account_id) REFERENCES workspace_account(id) ON DELETE SET NULL NOT VALID;
