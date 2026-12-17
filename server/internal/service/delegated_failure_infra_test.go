package service

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/dbid"
)

func seedInfraFailedTask(t *testing.T, f *delegatedFailureFixture, svc *TaskService, reason string) db.AgentTaskQueue {
	t.Helper()
	ctx := context.Background()
	id := f.insertWorkerTask(t, "failed", "", 1, 2)
	if _, err := f.pool.Exec(ctx, `UPDATE agent_task_queue SET failure_reason = $2, completed_at = now() WHERE id = $1`, id, reason); err != nil {
		t.Fatalf("set failure reason: %v", err)
	}
	failed, err := svc.Queries.GetAgentTask(ctx, id)
	if err != nil {
		t.Fatalf("reload failed task: %v", err)
	}
	return failed
}

func TestDelegatedFailureInfraSuppressionSkipsCoordinatorWake(t *testing.T) {
	ctx := context.Background()
	for _, reason := range []string{
		"runtime_recovery",
		"runtime_offline",
		"tier_exhausted",
		"queued_expired",
		"idle_watchdog",
		"prompt_policy_refused",
		"agent_error.model_not_found_or_unavailable",
		"agent_error.provider_quota_limit",
		"agent_error.provider_network",
	} {
		t.Run(reason, func(t *testing.T) {
			f, svc := seedDelegatedFailureFixture(t)
			failed := seedInfraFailedTask(t, f, svc, reason)
			handled, err := svc.recoverDelegatedTaskFailure(ctx, failed)
			if err != nil || !handled {
				t.Fatalf("infra recovery: handled=%v err=%v, want handled without error", handled, err)
			}
			if n := f.recoveryTasks(t, failed.ID); n != 0 {
				t.Fatalf("recovery tasks = %d, want 0 for infra failure", n)
			}
			comment, err := svc.Queries.GetDelegatedFailureRecoveryComment(ctx, db.GetDelegatedFailureRecoveryCommentParams{
				IssueID: util.MustParseUUID(f.issueID), WorkspaceID: util.MustParseUUID(f.workspaceID), SourceTaskID: failed.ID,
			})
			if err != nil {
				t.Fatalf("suppression comment missing: %v", err)
			}
			if !strings.HasPrefix(comment.Content, delegatedFailureInfraSuppressionPrefix) || !strings.Contains(comment.Content, reason) {
				t.Fatalf("suppression content = %q, want marker and reason %q", comment.Content, reason)
			}
			if !f.settled(t, comment.ID) || f.pending(t, svc, comment.ID) {
				t.Fatal("suppression comment must be settled and out of the replay outbox")
			}
		})
	}
}

func TestDelegatedFailureAgentReasonStillWakesCoordinator(t *testing.T) {
	ctx := context.Background()
	f, svc := seedDelegatedFailureFixture(t)
	failed := seedInfraFailedTask(t, f, svc, "agent_error.unknown")
	if handled, err := svc.recoverDelegatedTaskFailure(ctx, failed); err != nil || !handled {
		t.Fatalf("agent-side recovery: handled=%v err=%v", handled, err)
	}
	if n := f.recoveryTasks(t, failed.ID); n != 1 {
		t.Fatalf("recovery tasks = %d, want 1 for an agent-side failure", n)
	}
}

func TestDelegatedFailureInfraReplaySettlesLegacyComment(t *testing.T) {
	ctx := context.Background()
	f, svc := seedDelegatedFailureFixture(t)
	failed := seedInfraFailedTask(t, f, svc, "runtime_recovery")
	comment, err := svc.Queries.CreateComment(ctx, db.CreateCommentParams{
		ID:           dbid.NewV7(),
		IssueID:      util.MustParseUUID(f.issueID),
		WorkspaceID:  util.MustParseUUID(f.workspaceID),
		AuthorType:   "system",
		AuthorID:     pgtype.UUID{Valid: true},
		Content:      "A delegated run failed; the coordinator was notified to resume.",
		Type:         delegatedFailureRecoveryCommentType,
		SourceTaskID: failed.ID,
	})
	if err != nil {
		t.Fatalf("seed legacy recovery comment: %v", err)
	}
	legacy := comment.Comment()
	if !f.pending(t, svc, legacy.ID) {
		t.Fatal("legacy comment must be pending before replay")
	}
	if _, err := svc.dispatchDelegatedFailureRecoveryComment(ctx, legacy, pgtype.UUID{}); err != nil {
		t.Fatalf("replay legacy infra comment: %v", err)
	}
	if !f.settled(t, legacy.ID) {
		t.Fatal("replay of an unsettled infra comment must settle it")
	}
	if n := f.recoveryTasks(t, failed.ID); n != 0 {
		t.Fatalf("recovery tasks = %d, want 0 after replay suppression", n)
	}
}

func TestDelegatedFailureInfraEscapeHatchWakesSecondFailure(t *testing.T) {
	ctx := context.Background()
	f, svc := seedDelegatedFailureFixture(t)
	first := seedInfraFailedTask(t, f, svc, "runtime_recovery")
	if handled, err := svc.recoverDelegatedTaskFailure(ctx, first); err != nil || !handled {
		t.Fatalf("first infra recovery: handled=%v err=%v", handled, err)
	}
	if n := f.recoveryTasks(t, first.ID); n != 0 {
		t.Fatalf("first recovery tasks = %d, want 0", n)
	}
	second := seedInfraFailedTask(t, f, svc, "agent_error.model_not_found_or_unavailable")
	if handled, err := svc.recoverDelegatedTaskFailure(ctx, second); err != nil || !handled {
		t.Fatalf("second infra recovery: handled=%v err=%v", handled, err)
	}
	if n := f.recoveryTasks(t, second.ID); n != 1 {
		t.Fatalf("second recovery tasks = %d, want 1 from the escape hatch", n)
	}
	// Replaying the intentional wake must not settle it as a suppression.
	comment, err := svc.Queries.GetDelegatedFailureRecoveryComment(ctx, db.GetDelegatedFailureRecoveryCommentParams{
		IssueID: util.MustParseUUID(f.issueID), WorkspaceID: util.MustParseUUID(f.workspaceID), SourceTaskID: second.ID,
	})
	if err != nil {
		t.Fatalf("load escape-hatch recovery comment: %v", err)
	}
	if _, err := svc.dispatchDelegatedFailureRecoveryComment(ctx, comment, pgtype.UUID{}); err != nil {
		t.Fatalf("replay escape-hatch recovery comment: %v", err)
	}
	if n := f.recoveryTasks(t, second.ID); n != 1 {
		t.Fatalf("escape-hatch recovery tasks after replay = %d, want 1", n)
	}
}
