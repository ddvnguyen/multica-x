package service

import (
	"context"
	"encoding/json"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/protocol"
)

// A wakeup starts nothing on an issue without real activity for
// wakeupStaleAfter, or in a cancelled or archived project (M-706).
const (
	wakeupStaleAfter          = 72 * time.Hour
	wakeupPausedStale         = "stale"
	wakeupPausedProjectClosed = "project_closed"
	// Marks a "wake now" input that an agent's run asked for.
	wakeupAgentTaskKey = "agent_task_id"
)

var wakeupBlockMessages = map[string]string{
	wakeupPausedStale:         "Wakeup disabled: no real activity on the issue for 72 hours",
	wakeupPausedProjectClosed: "Wakeup disabled: the issue's project is cancelled or archived",
}

func wakeupProjectClosed(ctx context.Context, tx pgx.Tx, issue db.Issue) (bool, error) {
	if !issue.ProjectID.Valid {
		return false, nil
	}
	var closed bool
	err := tx.QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM project WHERE id=$1 AND workspace_id=$2 AND (status='cancelled' OR archived_at IS NOT NULL))",
		issue.ProjectID, issue.WorkspaceID).Scan(&closed)
	return closed, err
}

// wakeupInputIsActivity reports whether a pending input is itself real
// activity: a condition that became true, a status change or a member's action.
// Schedules, deadlines and agents' comments or runs are not.
func wakeupInputIsActivity(r db.IssueWakeupReceipt) bool {
	if r.EventType == wakeupConditionEventType || r.EventType == "issue.status_changed" {
		return true
	}
	var payload struct {
		ActorType string `json:"actor_type"`
		AgentTask string `json:"agent_task_id"`
	}
	_ = json.Unmarshal(r.Payload, &payload)
	return payload.ActorType == "member" && payload.AgentTask == ""
}

// issueHasRealActivity reports whether anything after since counts as real
// activity on the issue. issue.last_activity_at is not usable: every comment
// bumps it, including a wakeup run's "nothing changed" note.
func issueHasRealActivity(ctx context.Context, tx pgx.Tx, issue db.Issue, receipts []db.IssueWakeupReceipt, since time.Time) (bool, error) {
	if issue.CreatedAt.Time.After(since) {
		return true, nil
	}
	for _, r := range receipts {
		if r.CreatedAt.Time.After(since) && wakeupInputIsActivity(r) {
			return true, nil
		}
	}
	var recent bool
	err := tx.QueryRow(ctx, `SELECT
 EXISTS(SELECT 1 FROM comment WHERE issue_id=$1 AND author_type='member' AND created_at>$2)
 OR EXISTS(SELECT 1 FROM activity_log WHERE issue_id=$1 AND created_at>$2
   AND (actor_type='member' OR action IN ('status_changed','duplicate_marked','duplicate_unmarked')))
 OR EXISTS(SELECT 1 FROM agent_task_queue WHERE issue_id=$1 AND status='completed' AND completed_at>$2
   AND context->>'wakeup_id' IS NULL)
 OR EXISTS(SELECT 1 FROM issue_wakeup_receipt r JOIN issue_wakeup w ON w.id=r.wakeup_id
   WHERE w.issue_id=$1 AND r.event_type=$3 AND r.created_at>$2 AND r.payload->>$4::text IS NULL)
 OR EXISTS(SELECT 1 FROM issue_pull_request l JOIN github_pull_request p ON p.id=l.pull_request_id
   WHERE l.issue_id=$1 AND GREATEST(l.linked_at,p.pr_created_at,p.pr_updated_at,p.merged_at,p.closed_at)>$2)
 OR EXISTS(SELECT 1 FROM issue_vcs_pull_request l JOIN vcs_pull_request p ON p.id=l.pull_request_id
   WHERE l.issue_id=$1 AND GREATEST(l.linked_at,p.pr_created_at,p.pr_updated_at,p.merged_at,p.closed_at)>$2)`,
		issue.ID, since, wakeupManualEventType, wakeupAgentTaskKey).Scan(&recent)
	return recent, err
}

// wakeupBlockReason returns why a firing of an agent or member rule must start
// no run, or "" when it may.
func wakeupBlockReason(ctx context.Context, tx pgx.Tx, issue db.Issue, receipts []db.IssueWakeupReceipt, now time.Time) (string, error) {
	closed, err := wakeupProjectClosed(ctx, tx, issue)
	if err != nil || closed {
		return wakeupPausedProjectClosed, err
	}
	recent, err := issueHasRealActivity(ctx, tx, issue, receipts, now.Add(-wakeupStaleAfter))
	if err != nil || recent {
		return "", err
	}
	return wakeupPausedStale, nil
}

// dropBlockedWakeup withdraws a blocked rule's inputs and unstarted runs and
// records why. A platform rule stays on: it is not anyone's to re-enable.
func dropBlockedWakeup(ctx context.Context, tx pgx.Tx, q *db.Queries, w db.IssueWakeup, reason string) (wakeupActivity, []db.AgentTaskQueue, error) {
	stmt := "UPDATE issue_wakeup SET enabled=false,next_fire_at=NULL,disabled_at=COALESCE(disabled_at,now()),last_error=$2,updated_at=now() WHERE id=$1"
	if w.SystemRule.Valid {
		stmt = "UPDATE issue_wakeup SET last_error=$2 WHERE id=$1"
	}
	if _, err := tx.Exec(ctx, stmt, w.ID, wakeupBlockMessages[reason]); err != nil {
		return wakeupActivity{}, nil, err
	}
	if err := q.DiscardWakeupReceipts(ctx, w.ID); err != nil {
		return wakeupActivity{}, nil, err
	}
	tasks, err := q.CancelUnstartedWakeupTasks(ctx, util.UUIDToString(w.ID))
	if err != nil {
		return wakeupActivity{}, nil, err
	}
	activity, err := recordWakeupActivity(ctx, q, w, wakeupActivityPaused, "system", pgtype.UUID{}, map[string]any{"reason": reason})
	return activity, tasks, err
}

func (s *IssueWakeupService) broadcastCancelledWakeupRuns(ctx context.Context, tasks []db.AgentTaskQueue) {
	for _, task := range tasks {
		s.Tasks.broadcastTaskEvent(ctx, protocol.EventTaskCancelled, task)
	}
}
