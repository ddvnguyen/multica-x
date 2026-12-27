-- NOT VALID: rows written without the key may name a deleted account.
ALTER TABLE agent ADD CONSTRAINT agent_account_id_fkey
    FOREIGN KEY (account_id) REFERENCES workspace_account(id) ON DELETE SET NULL NOT VALID;
ALTER TABLE agent_task_queue ADD CONSTRAINT agent_task_queue_account_id_fkey
    FOREIGN KEY (account_id) REFERENCES workspace_account(id) ON DELETE SET NULL NOT VALID;
ALTER TABLE workspace_account ADD CONSTRAINT workspace_account_workspace_id_fkey
    FOREIGN KEY (workspace_id) REFERENCES workspace(id) ON DELETE CASCADE NOT VALID;
ALTER TABLE workspace_account ADD CONSTRAINT workspace_account_created_by_fkey
    FOREIGN KEY (created_by) REFERENCES "user"(id) NOT VALID;
ALTER TABLE feedback ADD CONSTRAINT feedback_issue_id_fkey
    FOREIGN KEY (issue_id) REFERENCES issue(id) ON DELETE SET NULL NOT VALID;
ALTER TABLE issue_decision_record ADD CONSTRAINT issue_decision_record_supersedes_id_fkey
    FOREIGN KEY (supersedes_id) REFERENCES issue_decision_record(id) DEFERRABLE INITIALLY DEFERRED NOT VALID;
ALTER TABLE moct_pending_notified ADD CONSTRAINT moct_pending_notified_workspace_id_fkey
    FOREIGN KEY (workspace_id) REFERENCES workspace(id) ON DELETE CASCADE NOT VALID;
ALTER TABLE session_context_cursor ADD CONSTRAINT session_context_cursor_workspace_id_fkey
    FOREIGN KEY (workspace_id) REFERENCES workspace(id) ON DELETE CASCADE NOT VALID;
ALTER TABLE task_step_telemetry ADD CONSTRAINT task_step_telemetry_task_id_fkey
    FOREIGN KEY (task_id) REFERENCES agent_task_queue(id) ON DELETE CASCADE NOT VALID;
