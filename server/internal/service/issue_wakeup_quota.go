package service

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
)

// wakeupDuplicateWindow is the rapid-duplicate coalescing window (M-989):
// a second trigger for the same (issue, agent) within this window must not
// start a second concurrent run.
const wakeupDuplicateWindow = 120 * time.Second

// agentLatestQuotaWall reports whether the agent's most recent terminal task
// ended on a provider quota/rate wall that is still cooling. It reuses the
// existing persisted failure_reason/error pair and the same reset parser that
// armed the tier member cooldown (M-695/M-989), so no parallel quota state is
// introduced. A later completed run clears the wall naturally because only the
// newest terminal row is inspected.
func agentLatestQuotaWall(ctx context.Context, tx pgx.Tx, agentID pgtype.UUID, now time.Time) (time.Time, bool) {
	var reason, errMsg string
	var failedAt time.Time
	err := tx.QueryRow(ctx, `
		SELECT COALESCE(failure_reason, ''), COALESCE(error, ''), COALESCE(completed_at, created_at)
		FROM agent_task_queue
		WHERE agent_id = $1
		  AND status IN ('completed', 'failed', 'cancelled')
		ORDER BY COALESCE(completed_at, created_at) DESC
		LIMIT 1`, agentID).Scan(&reason, &errMsg, &failedAt)
	if err != nil || reason == "" && errMsg == "" {
		return time.Time{}, false
	}
	// Anchor the reset parse to the failure time, not read time: a dateless
	// "resets 9:10am" would otherwise roll forward to tomorrow forever.
	return providerQuotaBlockedUntil(reason, errMsg, failedAt, now)
}

// recentActiveIssueTask finds a run for (issue, agent) created inside
// wakeupDuplicateWindow that can still absorb or cover a new trigger: queued,
// dispatched, running or waiting for a local directory. nonWakeup is true when
// the task was started by a human/ordinary trigger rather than another wakeup
// (context.wakeup_id is empty), which is the condition under which a
// failure-evidence wake may be dropped.
func recentActiveIssueTask(ctx context.Context, tx pgx.Tx, issueID, agentID pgtype.UUID, now time.Time) (taskID pgtype.UUID, status string, nonWakeup bool, ok bool) {
	err := tx.QueryRow(ctx, `
		SELECT id, status, (context->>'wakeup_id') IS NULL
		FROM agent_task_queue
		WHERE issue_id = $1 AND agent_id = $2
		  AND status IN ('queued', 'dispatched', 'running', 'waiting_local_directory')
		  AND created_at > $3
		ORDER BY created_at DESC
		LIMIT 1`, issueID, agentID, now.Add(-wakeupDuplicateWindow)).Scan(&taskID, &status, &nonWakeup)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return pgtype.UUID{}, "", false, false
		}
		return pgtype.UUID{}, "", false, false
	}
	return taskID, status, nonWakeup, true
}
