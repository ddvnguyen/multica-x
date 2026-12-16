-- M-928: resume Role-assigned autopilots stranded by runtime teardown.
--
-- Roles are runtimeless by design (the run resolves a tier at enqueue), so
-- pausing a Role-assigned autopilot for agent_runtime_required has no path
-- back: no runtime will ever be bound to the Role. This stranded e.g. the
-- Leader hourly deep checkup assigned to the Lead Role. Future pauses exclude
-- Roles in application code (TeardownRuntime, runtime access revocation, squad
-- leader rotation); this statement only resumes the already-stranded rows.
UPDATE autopilot a
SET status = 'active',
    pause_reason = NULL,
    updated_at = now()
WHERE a.status = 'paused'
  AND a.pause_reason = 'agent_runtime_required'
  AND (
    (a.assignee_type = 'agent' AND EXISTS (
      SELECT 1 FROM agent g WHERE g.id = a.assignee_id AND g.subtype = 'role'
    ))
    OR
    (a.assignee_type = 'squad' AND EXISTS (
      SELECT 1 FROM squad s JOIN agent g ON g.id = s.leader_id
      WHERE s.id = a.assignee_id AND g.subtype = 'role'
    ))
  );
