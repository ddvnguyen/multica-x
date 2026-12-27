package service

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/dbid"
	"github.com/multica-ai/multica/server/pkg/taskfailure"
)

const (
	// delegatedFailureInfraSuppressionPrefix marks the platform comments this
	// path writes instead of waking a coordinator. It is also the escape
	// hatch's durable record of how many failures were suppressed.
	delegatedFailureInfraSuppressionPrefix = "delegated task failed ("
	delegatedFailureInfraEscapeWindow      = 2 * time.Hour
	delegatedFailureInfraEscapeScanLimit   = int32(200)
	// The first infra failure on an issue is suppressed; a second one inside
	// the window still wakes the coordinator once so a stuck card is not
	// left unattended.
	delegatedFailureInfraEscapeAfter = 1
)

// delegatedQuotaBackoffMMX holds a recovery wake while the failed run waits
// out a provider quota (M-989). The upstream stop-rule tests turn it off.
var delegatedQuotaBackoffMMX = providerQuotaBlockedUntil

// delegatedFailureInfraIssue resolves the issue that owns the failed task's
// recovery signal. A zero Issue means nothing can be commented on; callers
// still suppress the wake because there is no coordinator to wake either.
func delegatedFailureInfraIssue(ctx context.Context, q *db.Queries, failed db.AgentTaskQueue) (db.Issue, error) {
	if !failed.DelegatedFromTaskID.Valid {
		return db.Issue{}, nil
	}
	source, err := q.GetAgentTask(ctx, failed.DelegatedFromTaskID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return db.Issue{}, nil
		}
		return db.Issue{}, fmt.Errorf("load delegation source for infra suppression: %w", err)
	}
	if !source.IssueID.Valid {
		return db.Issue{}, nil
	}
	// The coordinator issue owns the recovery signal even when the failed
	// worker ran on a different issue, so it also owns the suppression note.
	issue, err := q.GetIssue(ctx, source.IssueID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return db.Issue{}, nil
		}
		return db.Issue{}, fmt.Errorf("load issue for infra suppression: %w", err)
	}
	return issue, nil
}

// shouldSuppressDelegatedFailureInfra reports whether a failed delegated task
// should skip the coordinator wake because the failure is infra-attributable.
// A prior suppression on the same issue inside the window trips the escape
// hatch and returns false, letting exactly one wake through for a stuck card.
func shouldSuppressDelegatedFailureInfra(ctx context.Context, q *db.Queries, failed db.AgentTaskQueue) (bool, error) {
	if !failed.DelegatedFromTaskID.Valid || failed.AutopilotRunID.Valid ||
		failed.Status != "failed" || !failed.FailureReason.Valid {
		return false, nil
	}
	reason := failed.FailureReason.String
	if !taskfailure.IsInfraFailure(reason) {
		return false, nil
	}
	issue, err := delegatedFailureInfraIssue(ctx, q, failed)
	if err != nil || !issue.ID.Valid {
		return err == nil, err
	}
	since := pgtype.Timestamptz{Time: time.Now().Add(-delegatedFailureInfraEscapeWindow), Valid: true}
	comments, err := q.ListCommentsSinceForIssue(ctx, db.ListCommentsSinceForIssueParams{
		IssueID:     issue.ID,
		WorkspaceID: issue.WorkspaceID,
		CreatedAt:   since,
		Limit:       delegatedFailureInfraEscapeScanLimit,
	})
	if err != nil {
		return false, fmt.Errorf("count recent infra suppressions: %w", err)
	}
	prior := 0
	for _, comment := range comments {
		if comment.AuthorType == "system" && comment.Type == delegatedFailureRecoveryCommentType &&
			comment.SourceTaskID.Valid && strings.HasPrefix(comment.Content, delegatedFailureInfraSuppressionPrefix) {
			prior++
		}
	}
	return prior <= delegatedFailureInfraEscapeAfter-1, nil
}

// recordDelegatedFailureInfraSuppression writes one settled platform comment
// per failed task. It shares the recovery comment's (issue, workspace, failed
// task) idempotency key and locks the same failed-task row, so a concurrent
// sweep and the terminal write cannot create two signals. Settling in the same
// transaction removes the comment from the replay outbox: no recovery task is
// ever created and no mention notification is published.
func (s *TaskService) recordDelegatedFailureInfraSuppression(ctx context.Context, failedID pgtype.UUID, reason string) error {
	return s.runInTx(ctx, func(qtx *db.Queries) error {
		locked, err := qtx.GetAgentTaskForDelegatedFailureUpdate(ctx, failedID)
		if err != nil {
			return fmt.Errorf("lock failed task for infra suppression: %w", err)
		}
		issue, err := delegatedFailureInfraIssue(ctx, qtx, locked)
		if err != nil || !issue.ID.Valid {
			return err
		}
		params := db.GetDelegatedFailureRecoveryCommentParams{
			IssueID:      issue.ID,
			WorkspaceID:  issue.WorkspaceID,
			SourceTaskID: locked.ID,
		}
		existing, err := qtx.GetDelegatedFailureRecoveryComment(ctx, params)
		if err == nil {
			if existing.RecoverySettledAt.Valid {
				return nil
			}
			if _, err := qtx.SettleDelegatedFailureRecoveryComment(ctx, existing.ID); err != nil {
				return fmt.Errorf("settle pre-existing infra recovery comment: %w", err)
			}
			return nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("find infra suppression comment: %w", err)
		}
		created, err := qtx.CreateComment(ctx, db.CreateCommentParams{
			ID:           dbid.NewV7(),
			IssueID:      issue.ID,
			WorkspaceID:  issue.WorkspaceID,
			AuthorType:   "system",
			AuthorID:     pgtype.UUID{Valid: true},
			Content:      fmt.Sprintf("%s%s); infra-class, not woken", delegatedFailureInfraSuppressionPrefix, reason),
			Type:         delegatedFailureRecoveryCommentType,
			SourceTaskID: locked.ID,
		})
		if err != nil {
			return fmt.Errorf("create infra suppression comment: %w", err)
		}
		if _, err := qtx.SettleDelegatedFailureRecoveryComment(ctx, created.Comment().ID); err != nil {
			return fmt.Errorf("settle infra suppression comment: %w", err)
		}
		return nil
	})
}

// observeDelegatedFailureInfraSuppression emits the per-action telemetry that
// makes a suppressed wake visible: a Prometheus counter by reason and one
// structured log line per decision.
func (s *TaskService) observeDelegatedFailureInfraSuppression(failed db.AgentTaskQueue, reason string) {
	if s.Metrics != nil {
		s.Metrics.RecordDelegatedFailureSuppressed(reason)
	}
	slog.Info("delegated_failure_suppressed",
		"decision", "infra_class_not_woken",
		"task_id", util.UUIDToString(failed.ID),
		"issue_id", util.UUIDToString(failed.IssueID),
		"failure_reason", reason,
	)
}
