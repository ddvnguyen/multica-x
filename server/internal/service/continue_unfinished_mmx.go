package service

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// M-1300: bounded delegated-run handback. A non-assignee worker that finishes
// a delegated run cleanly hands the card back to its assignee once; storm
// guardrails (single hop, cooldown, caps, busy/idle/closed checks) make the
// follow-up bounded and observable under reason "delegated_handback".
const (
	delegatedHandbackReason        = "delegated_handback"
	delegatedHandbackDestination   = "assignee"
	delegatedHandbackCooldown      = 15 * time.Minute
	delegatedHandbackDailyCap      = 3
	delegatedHandbackIdleWindow    = 72 * time.Hour
	delegatedHandbackCappedAction  = "turn_end_router_handback_capped"
	delegatedHandbackChainMaxDepth = 32
	delegatedHandbackAssigneeNote  = "When finished on a card assigned to another agent, @mention the assignee in your final comment to hand back."
)

// turnEndRouterTaskIsDerived reports whether the task was enqueued by the
// turn-end router (origin=derived). Such runs are never handback sources, so a
// handback cannot ping-pong back through the router.
func turnEndRouterTaskIsDerived(task db.AgentTaskQueue) bool {
	var taskContext turnEndRouterContext
	if json.Unmarshal(task.Context, &taskContext) != nil {
		return false
	}
	return taskContext.TurnEndRouter.Origin == "derived"
}

func (s *TaskService) delegatedHandbackInTx(ctx context.Context, qtx *db.Queries, issue db.Issue, task db.AgentTaskQueue, step, mode string) (string, string, error) {
	// Single hop: a derived run or a rerun chain that already carries
	// delegated_handback must never trigger another automatic handback.
	if turnEndRouterTaskIsDerived(task) {
		return "suppressed:delegated_handback_hop", "", nil
	}
	if reason, destination := turnEndRouterTaskRouting(task); reason != "" || destination != "" {
		return "suppressed:delegated_handback_hop", "", nil
	}
	if chained, err := delegatedHandbackChainCarriesReason(ctx, qtx, task); err != nil {
		return "", "", err
	} else if chained {
		return "suppressed:delegated_handback_hop", "", nil
	}
	if alreadyQueued, err := delegatedHandbackQueuedForSource(ctx, qtx, issue.ID, task.ID); err != nil {
		return "", "", err
	} else if alreadyQueued {
		return "suppressed:delegated_handback_duplicate", "", nil
	}

	// Stale / parked / closed cards are not handed back.
	if idle, err := delegatedHandbackIssueIdle(ctx, qtx, issue, task); err != nil {
		return "", "", err
	} else if idle {
		return "suppressed:delegated_handback_idle", "", nil
	}
	if issue.ProjectID.Valid {
		project, err := qtx.GetProjectInWorkspace(ctx, db.GetProjectInWorkspaceParams{ID: issue.ProjectID, WorkspaceID: issue.WorkspaceID})
		if err != nil {
			if !errorsIsNoRows(err) {
				return "", "", fmt.Errorf("load project for delegated handback: %w", err)
			}
		} else if project.Status == "cancelled" || project.ArchivedAt.Valid {
			return "suppressed:delegated_handback_project_closed", "", nil
		}
	}
	if changed, err := delegatedHandbackReassignedAfterRun(ctx, qtx, issue, task); err != nil {
		return "", "", err
	} else if changed {
		return "suppressed:delegated_handback_reassigned", "", nil
	}

	// Never queue behind a busy assignee.
	busy, err := qtx.HasActiveTaskForAgentOnIssue(ctx, db.HasActiveTaskForAgentOnIssueParams{IssueID: issue.ID, AgentID: issue.AssigneeID})
	if err != nil {
		return "", "", fmt.Errorf("assignee active task check: %w", err)
	}
	if busy {
		return "suppressed:delegated_handback_assignee_busy", "", nil
	}

	// Per-issue cooldown, delegated-handback daily cap, and the shared
	// turn-end-router derived-run daily cap.
	stats, err := qtx.DelegatedHandbackStatsForIssue(ctx, issue.ID)
	if err != nil {
		return "", "", fmt.Errorf("delegated handback stats: %w", err)
	}
	if stats.RecentCount >= delegatedHandbackDailyCap {
		if err := s.recordDelegatedHandbackCapNote(ctx, qtx, issue, task); err != nil {
			return "", "", err
		}
		return "suppressed:delegated_handback_daily_cap", "", nil
	}
	if stats.LastAt.Valid && time.Since(stats.LastAt.Time) < delegatedHandbackCooldown {
		return "suppressed:delegated_handback_cooldown", "", nil
	}
	dayCount, err := qtx.CountTurnEndRouterRunsSince(ctx, issue.ID)
	if err != nil {
		return "", "", fmt.Errorf("daily derived-run cap: %w", err)
	}
	if dayCount.RunCount >= maxDerivedRunsPerIssue24h {
		if err := s.recordDelegatedHandbackCapNote(ctx, qtx, issue, task); err != nil {
			return "", "", err
		}
		return "suppressed:delegated_handback_daily_cap", "", nil
	}

	// 2-minute router dedupe and the duplicate-state guard, keyed to the
	// handback destination so it cannot collide with role routes.
	if recent, err := qtx.CountRecentTurnEndRouterRuns(ctx, db.CountRecentTurnEndRouterRunsParams{IssueID: issue.ID, SourceTaskID: task.ID}); err != nil {
		return "", "", fmt.Errorf("recent derived-run guard: %w", err)
	} else if recent > 0 {
		return "suppressed:delegated_handback_dedupe", "", nil
	}
	commentCount, err := qtx.CountComments(ctx, db.CountCommentsParams{IssueID: issue.ID, WorkspaceID: issue.WorkspaceID})
	if err != nil {
		return "", "", fmt.Errorf("capture router comment baseline: %w", err)
	}
	headSHA, ok := issueReviewHeadSHA(ctx, qtx, issue.ID)
	if !ok {
		return "", "", fmt.Errorf("capture router PR baseline")
	}
	stateHash := turnEndRouterStateHash(issue, commentCount, headSHA, false)
	seen, err := qtx.HasTurnEndRouterStateHash(ctx, db.HasTurnEndRouterStateHashParams{IssueID: issue.ID, StateHash: stateHash, Destination: delegatedHandbackDestination})
	if err != nil {
		return "", "", fmt.Errorf("state hash dedupe: %w", err)
	}
	if seen {
		return "suppressed:delegated_handback_duplicate_state", "", nil
	}

	// Respect assignee availability and quota; park cleanly instead of
	// retrying in a tight loop.
	availability, availErr := isAssignedRouterAgentAvailable(ctx, qtx, issue, issue.AssigneeID, s.FeatureFlags)
	if availErr != nil || availability != "available" {
		if availability == "" {
			availability = "unavailable"
		}
		slog.Info("turn-end-router: delegated handback suppressed by assignee availability",
			"issue_id", util.UUIDToString(issue.ID), "assignee_id", util.UUIDToString(issue.AssigneeID),
			"availability", availability, "reason", delegatedHandbackReason)
		return "suppressed:delegated_handback_assignee_" + availability, "", nil
	}

	if mode == "off" {
		return "suppressed:mode_off", "", nil
	}
	if mode == "shadow" {
		if err := s.recordShadowDecision(ctx, qtx, issue, delegatedHandbackReason, delegatedHandbackDestination); err != nil {
			return "", "", err
		}
		slog.Info("turn-end-router: would queue delegated handback",
			"issue_id", util.UUIDToString(issue.ID), "reason", delegatedHandbackReason, "destination", delegatedHandbackDestination)
		return "shadow:would_queue", "", nil
	}

	note := routerHandoffNote(delegatedHandbackDestination, delegatedHandbackReason, issue, step)
	txSvc := &TaskService{Queries: qtx, Bus: s.Bus, Metrics: s.Metrics, FeatureFlags: s.FeatureFlags}
	handed, err := txSvc.enqueueMentionTask(ctx, issue, issue.AssigneeID, pgtype.UUID{}, false, pgtype.UUID{}, false, note, pgtype.UUID{}, task.ID, OriginDerived)
	if err != nil {
		return "", "", fmt.Errorf("enqueue delegated handback: %w", err)
	}
	if err := qtx.SetTaskWorkflowStep(ctx, db.SetTaskWorkflowStepParams{ID: handed.ID, WorkflowStep: pgtype.Text{String: step, Valid: step != ""}}); err != nil {
		return "", "", fmt.Errorf("stamp delegated handback workflow step: %w", err)
	}
	if err := qtx.SetTaskTurnEndRouterContext(ctx, db.SetTaskTurnEndRouterContextParams{
		ID: handed.ID, Reason: delegatedHandbackReason, Destination: delegatedHandbackDestination, StateHash: stateHash,
		BaselineStatus: issue.Status, BaselineCommentCount: commentCount, BaselineHeadSha: headSHA,
	}); err != nil {
		return "", "", fmt.Errorf("stamp delegated handback router context: %w", err)
	}
	slog.Info("turn-end-router: queued delegated handback",
		"issue_id", util.UUIDToString(issue.ID), "task_id", util.UUIDToString(handed.ID),
		"assignee_id", util.UUIDToString(issue.AssigneeID), "reason", delegatedHandbackReason, "destination", delegatedHandbackDestination)
	return "queued:" + delegatedHandbackReason, util.UUIDToString(handed.ID), nil
}

// delegatedHandbackIssueIdle reports whether the card had been quiet for the
// idle window when the run started. The issue's own updated_at /
// last_activity_at cannot answer that: CreateComment bumps both, so the run's
// final report would always read as fresh activity.
func delegatedHandbackIssueIdle(ctx context.Context, q *db.Queries, issue db.Issue, task db.AgentTaskQueue) (bool, error) {
	since := task.StartedAt
	if !since.Valid {
		since = task.CreatedAt
	}
	if !since.Valid || !issue.CreatedAt.Valid {
		return false, nil
	}
	latest := issue.CreatedAt.Time
	observe := func(at pgtype.Timestamptz) {
		if at.Valid && at.Time.Before(since.Time) && at.Time.After(latest) {
			latest = at.Time
		}
	}
	comments, err := q.ListCommentsForIssue(ctx, db.ListCommentsForIssueParams{IssueID: issue.ID, WorkspaceID: issue.WorkspaceID, Limit: 200})
	if err != nil {
		return false, fmt.Errorf("load issue comments for delegated handback: %w", err)
	}
	for _, comment := range comments {
		observe(comment.CreatedAt)
	}
	activities, err := q.ListActivitiesForIssue(ctx, db.ListActivitiesForIssueParams{IssueID: issue.ID, Limit: 200})
	if err != nil {
		return false, fmt.Errorf("load issue activities for delegated handback: %w", err)
	}
	for _, activity := range activities {
		observe(activity.CreatedAt)
	}
	return since.Time.Sub(latest) >= delegatedHandbackIdleWindow, nil
}

func delegatedHandbackReassignedAfterRun(ctx context.Context, q *db.Queries, issue db.Issue, task db.AgentTaskQueue) (bool, error) {
	since := task.StartedAt
	if !since.Valid {
		since = task.CreatedAt
	}
	if !since.Valid {
		return false, nil
	}
	activities, err := q.ListActivitiesForIssue(ctx, db.ListActivitiesForIssueParams{IssueID: issue.ID, Limit: 20})
	if err != nil {
		return false, fmt.Errorf("load issue activities for delegated handback: %w", err)
	}
	after := since.Time.Add(time.Second)
	for _, activity := range activities {
		if activity.Action == "assignee_changed" && activity.CreatedAt.Valid && activity.CreatedAt.Time.After(after) {
			return true, nil
		}
	}
	return false, nil
}

func delegatedHandbackChainCarriesReason(ctx context.Context, q *db.Queries, task db.AgentTaskQueue) (bool, error) {
	current := task
	for hop := 0; hop < delegatedHandbackChainMaxDepth && current.RerunOfTaskID.Valid; hop++ {
		parent, err := q.GetAgentTask(ctx, current.RerunOfTaskID)
		if err != nil {
			if errorsIsNoRows(err) {
				return false, nil
			}
			return false, fmt.Errorf("load delegated handback chain parent: %w", err)
		}
		var taskContext turnEndRouterContext
		if json.Unmarshal(parent.Context, &taskContext) == nil &&
			taskContext.TurnEndRouter.Origin == "derived" &&
			taskContext.TurnEndRouter.Reason == delegatedHandbackReason {
			return true, nil
		}
		current = parent
	}
	return false, nil
}

func delegatedHandbackQueuedForSource(ctx context.Context, q *db.Queries, issueID, sourceTaskID pgtype.UUID) (bool, error) {
	tasks, err := q.ListTasksByIssue(ctx, issueID)
	if err != nil {
		return false, fmt.Errorf("list issue tasks for delegated handback: %w", err)
	}
	for _, candidate := range tasks {
		if !candidate.RerunOfTaskID.Valid || candidate.RerunOfTaskID != sourceTaskID {
			continue
		}
		var taskContext turnEndRouterContext
		if json.Unmarshal(candidate.Context, &taskContext) == nil &&
			taskContext.TurnEndRouter.Origin == "derived" &&
			taskContext.TurnEndRouter.Reason == delegatedHandbackReason {
			return true, nil
		}
	}
	return false, nil
}

func (s *TaskService) recordDelegatedHandbackCapNote(ctx context.Context, q *db.Queries, issue db.Issue, source db.AgentTaskQueue) error {
	activities, err := q.ListActivitiesForIssue(ctx, db.ListActivitiesForIssueParams{IssueID: issue.ID, Limit: 200})
	if err != nil {
		return fmt.Errorf("check delegated handback cap note: %w", err)
	}
	cutoff := time.Now().Add(-24 * time.Hour)
	for _, activity := range activities {
		if activity.Action == delegatedHandbackCappedAction && activity.CreatedAt.Valid && activity.CreatedAt.Time.After(cutoff) {
			return nil
		}
	}
	details, _ := json.Marshal(map[string]any{
		"source_task_id": util.UUIDToString(source.ID),
		"cap":            delegatedHandbackDailyCap,
		"window":         "24h",
	})
	if _, err := q.CreateActivity(ctx, db.CreateActivityParams{
		WorkspaceID: issue.WorkspaceID, IssueID: issue.ID,
		ActorType: pgtype.Text{String: "system", Valid: true},
		Action:    delegatedHandbackCappedAction, Details: details,
	}); err != nil {
		return fmt.Errorf("record delegated handback cap note: %w", err)
	}
	return nil
}
