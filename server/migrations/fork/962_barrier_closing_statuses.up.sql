-- M-1007: configurable barrier-closing statuses.
--
-- One predicate decides whether a blocker's status closes a barrier. The
-- baseline (unchanged) closes every barrier when the status is done/cancelled
-- or belongs to the done/closed category. Workspace setting
-- `barrier_closing_statuses` (a JSON array of status keys) ADDS statuses that
-- close STAGE barriers only (via = 'stage'). Manual blocked_by edges keep the
-- baseline: an explicit dependency is finished work, not a stage gate.
--
-- Changing the setting never touches issue rows, so no trigger runs and no
-- blockers_done wake fires retroactively for issues already in that status.
CREATE OR REPLACE FUNCTION issue_status_closes_barrier(ws uuid, status text, via text) RETURNS boolean
LANGUAGE sql STABLE AS $$
 SELECT status IN ('done','cancelled')
  OR EXISTS(SELECT 1 FROM issue_status s WHERE s.workspace_id=ws AND s.key=status AND s.category IN ('done','closed'))
  OR (via = 'stage' AND EXISTS(
   SELECT 1 FROM workspace w
   WHERE w.id=ws
    AND jsonb_typeof(w.settings->'barrier_closing_statuses') = 'array'
    AND w.settings->'barrier_closing_statuses' ? status))
$$;

CREATE OR REPLACE FUNCTION issue_has_open_blockers(ws uuid, target uuid) RETURNS boolean
LANGUAGE sql STABLE AS $$
 SELECT EXISTS(SELECT 1 FROM effective_issue_blocker b
 JOIN issue i ON i.id=b.blocker_issue_id AND i.workspace_id=b.workspace_id
 WHERE b.workspace_id=ws AND b.issue_id=target
 AND NOT issue_status_closes_barrier(ws, i.status, b.via))
$$;
