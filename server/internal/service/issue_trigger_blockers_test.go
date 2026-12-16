package service

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/multica-ai/multica/server/internal/dispatch"
	"github.com/multica-ai/multica/server/internal/events"
	"github.com/multica-ai/multica/server/internal/testutil"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// M-928: open blockers gate entry (assigns/creates landing in backlog or todo,
// and backlog promotions) but never suppress a handoff on a card that is
// already active. A declined entry names blocked_by_issue instead of vanishing
// with an empty reason.
func TestWillEnqueueRunBlockersGateEntryOnly(t *testing.T) {
	ctx := context.Background()
	pool := newResolveOriginatorPool(t)
	q := db.New(pool)
	bootstrap := testutil.New(pool, "", "")
	suffix := time.Now().UnixNano()
	userID := bootstrap.User(t, "blocker-owner", fmt.Sprintf("blocker-owner-%d@example.com", suffix))
	workspaceID := bootstrap.Workspace(t, "blocker gate", fmt.Sprintf("blocker-gate-%d", suffix))
	f := testutil.New(pool, workspaceID, userID)
	f.Member(t, workspaceID, userID, "owner")
	if err := q.SeedIssueStatusEntries(ctx, util.MustParseUUID(workspaceID)); err != nil {
		t.Fatalf("seed statuses: %v", err)
	}
	runtimeID := f.Runtime(t, "online runtime")
	agentID := f.Agent(t, "ready agent", runtimeID)
	svc := &IssueService{Queries: q, TaskService: NewTaskService(q, pool, nil, events.New())}

	blocker := f.Issue(t, "open blocker", testutil.Cols{"status": "todo"})
	closedBlocker := f.Issue(t, "closed blocker", testutil.Cols{"status": "done"})

	targetAt := func(status string) db.Issue {
		issueID := f.Issue(t, "target at "+status, testutil.Cols{
			"assignee_type": "agent", "assignee_id": agentID, "status": status,
		})
		f.Cleanup(t, `DELETE FROM agent_task_queue WHERE issue_id = $1`, issueID)
		issue, err := q.GetIssue(ctx, util.MustParseUUID(issueID))
		if err != nil {
			t.Fatalf("load issue: %v", err)
		}
		return issue
	}
	addBlocker := func(target db.Issue, blockerID string) {
		t.Helper()
		if err := q.AddIssueBlocker(ctx, db.AddIssueBlockerParams{
			WorkspaceID:    target.WorkspaceID,
			IssueID:        target.ID,
			BlockerIssueID: util.MustParseUUID(blockerID),
			CreatedByType:  "member",
			CreatedByID:    util.MustParseUUID(userID),
		}); err != nil {
			t.Fatalf("add blocker: %v", err)
		}
		t.Cleanup(func() {
			_ = q.RemoveIssueBlocker(ctx, db.RemoveIssueBlockerParams{
				WorkspaceID:    target.WorkspaceID,
				IssueID:        target.ID,
				BlockerIssueID: util.MustParseUUID(blockerID),
			})
		})
	}
	assign := func(issue db.Issue) IssueTriggerInput {
		return IssueTriggerInput{Issue: issue, PrevStatus: issue.Status, AssigneeChanged: true}
	}

	t.Run("assign into todo with open blocker declines with a reason", func(t *testing.T) {
		issue := targetAt("todo")
		addBlocker(issue, blocker)
		trigger, willRun := svc.WillEnqueueRun(ctx, assign(issue), IssueTriggerProbe{})
		if willRun || trigger.DeclineReason != dispatch.ReasonBlockedByIssue {
			t.Fatalf("WillEnqueueRun = run:%v reason:%q, want run:false reason:%q", willRun, trigger.DeclineReason, dispatch.ReasonBlockedByIssue)
		}
	})

	t.Run("assign on active stages with open blockers still enqueues", func(t *testing.T) {
		for _, status := range []string{"planing_2", "in_progress", "agent_review_deploy"} {
			issue := targetAt(status)
			addBlocker(issue, blocker)
			trigger, willRun := svc.WillEnqueueRun(ctx, assign(issue), IssueTriggerProbe{})
			if !willRun {
				t.Fatalf("status %s: WillEnqueueRun = run:false reason:%q, want a run", status, trigger.DeclineReason)
			}
		}
	})

	t.Run("promotion out of backlog with open blocker declines with a reason", func(t *testing.T) {
		issue := targetAt("todo")
		addBlocker(issue, blocker)
		in := IssueTriggerInput{Issue: issue, PrevStatus: "backlog", StatusChanged: true}
		trigger, willRun := svc.WillEnqueueRun(ctx, in, IssueTriggerProbe{})
		if willRun || trigger.DeclineReason != dispatch.ReasonBlockedByIssue {
			t.Fatalf("WillEnqueueRun = run:%v reason:%q, want run:false reason:%q", willRun, trigger.DeclineReason, dispatch.ReasonBlockedByIssue)
		}
	})

	t.Run("assign into backlog with open blocker stays deferred", func(t *testing.T) {
		issue := targetAt("backlog")
		addBlocker(issue, blocker)
		trigger, willRun := svc.WillEnqueueRun(ctx, assign(issue), IssueTriggerProbe{})
		if willRun || trigger.DeclineReason != dispatch.ReasonDeferred {
			t.Fatalf("WillEnqueueRun = run:%v reason:%q, want run:false reason:%q", willRun, trigger.DeclineReason, dispatch.ReasonDeferred)
		}
	})

	t.Run("closed blockers do not gate entry", func(t *testing.T) {
		issue := targetAt("todo")
		addBlocker(issue, closedBlocker)
		trigger, willRun := svc.WillEnqueueRun(ctx, assign(issue), IssueTriggerProbe{})
		if !willRun {
			t.Fatalf("WillEnqueueRun = run:false reason:%q, want a run", trigger.DeclineReason)
		}
	})

	t.Run("no blockers still enqueues on entry", func(t *testing.T) {
		issue := targetAt("todo")
		trigger, willRun := svc.WillEnqueueRun(ctx, assign(issue), IssueTriggerProbe{})
		if !willRun {
			t.Fatalf("WillEnqueueRun = run:false reason:%q, want a run", trigger.DeclineReason)
		}
	})
}
