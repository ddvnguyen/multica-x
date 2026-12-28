-- name: HasScheduledIssueWakeup :one
-- A rule on the issue that will still fire on its own (at, every, cron or a
-- condition check), for any target. Platform rules do not count: they are not
-- a wait the run armed.
SELECT EXISTS(SELECT 1 FROM issue_wakeup
WHERE workspace_id= @workspace_id AND issue_id= @issue_id AND enabled AND disabled_at IS NULL
 AND system_rule IS NULL AND next_fire_at > now());
