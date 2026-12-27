-- v0.17.4 sync (M-953): the database carries no foreign keys (MUL-11577).
-- DemoteAgentsOnAccountDelete releases both references when an account is
-- deleted, which is what ON DELETE SET NULL did.
ALTER TABLE agent DROP CONSTRAINT IF EXISTS agent_account_id_fkey;
ALTER TABLE agent_task_queue DROP CONSTRAINT IF EXISTS agent_task_queue_account_id_fkey;
-- The fork's other keys go the same way. Delete paths clean these rows up:
-- DeleteTaskBatch, DeleteIssueDependents and the workspace teardown.
ALTER TABLE workspace_account DROP CONSTRAINT IF EXISTS workspace_account_workspace_id_fkey;
ALTER TABLE workspace_account DROP CONSTRAINT IF EXISTS workspace_account_created_by_fkey;
ALTER TABLE feedback DROP CONSTRAINT IF EXISTS feedback_issue_id_fkey;
ALTER TABLE issue_decision_record DROP CONSTRAINT IF EXISTS issue_decision_record_supersedes_id_fkey;
ALTER TABLE moct_pending_notified DROP CONSTRAINT IF EXISTS moct_pending_notified_workspace_id_fkey;
ALTER TABLE session_context_cursor DROP CONSTRAINT IF EXISTS session_context_cursor_workspace_id_fkey;
ALTER TABLE task_step_telemetry DROP CONSTRAINT IF EXISTS task_step_telemetry_task_id_fkey;
