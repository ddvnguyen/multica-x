package handler

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/middleware"
	"github.com/multica-ai/multica/server/internal/testutil"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// M-994 acceptance tests: mention + assign coalescing (30s window, same actor).
// Pins the behaviour the Architect required in review:
// mention->assign and assign->mention each leave one task, a >30s gap leaves two,
// a member actor leaves two, and the folded comment survives in the winning task.

type m994Fixture struct {
	issueID, targetID, actorID      string
	targetRuntimeID, actorRuntimeID string
	issue                           db.Issue
}

func m994Setup(t *testing.T, issueNumber int) m994Fixture {
	t.Helper()
	if testHandler == nil || testPool == nil {
		t.Skip("database not available")
	}
	suffix := strings.ReplaceAll(t.Name(), "/", "-")
	targetID := createHandlerTestAgent(t, "m994-target-"+suffix, nil)
	actorID := createHandlerTestAgent(t, "m994-actor-"+suffix, nil)
	issueID := dbfx.Issue(t, "m994-issue-"+suffix, testutil.Cols{
		"status": "in_progress", "assignee_type": "agent", "assignee_id": targetID, "number": issueNumber,
	})
	var targetRuntimeID, actorRuntimeID string
	if err := testPool.QueryRow(context.Background(), "SELECT runtime_id::text FROM agent WHERE id = $1", targetID).Scan(&targetRuntimeID); err != nil {
		t.Fatalf("load target runtime: %v", err)
	}
	if err := testPool.QueryRow(context.Background(), "SELECT runtime_id::text FROM agent WHERE id = $1", actorID).Scan(&actorRuntimeID); err != nil {
		t.Fatalf("load actor runtime: %v", err)
	}
	issue, err := testHandler.Queries.GetIssue(context.Background(), util.MustParseUUID(issueID))
	if err != nil {
		t.Fatalf("load issue: %v", err)
	}
	t.Cleanup(func() {
		testPool.Exec(context.Background(), "DELETE FROM agent_task_queue WHERE issue_id = $1", issueID)
	})
	return m994Fixture{issueID: issueID, targetID: targetID, actorID: actorID, targetRuntimeID: targetRuntimeID, actorRuntimeID: actorRuntimeID, issue: issue}
}

func (f m994Fixture) actorCtx(t *testing.T) context.Context {
	t.Helper()
	taskID := dbfx.Task(t, f.actorID, testutil.Cols{"issue_id": f.issueID, "runtime_id": f.actorRuntimeID})
	return middleware.WithTaskRun(context.Background(), middleware.TaskRun{TaskID: util.MustParseUUID(taskID)})
}

func m994QueuedCount(t *testing.T, f m994Fixture) int {
	t.Helper()
	var n int
	if err := testPool.QueryRow(context.Background(), "SELECT count(*) FROM agent_task_queue WHERE issue_id = $1 AND agent_id = $2 AND status = 'queued'", f.issueID, f.targetID).Scan(&n); err != nil {
		t.Fatalf("count queued tasks: %v", err)
	}
	return n
}

func m994Comment(t *testing.T, f m994Fixture, content, authorID string) string {
	t.Helper()
	if authorID == "" {
		return dbfx.Comment(t, f.issueID, content)
	}
	return dbfx.Comment(t, f.issueID, content, testutil.Cols{"author_type": "agent", "author_id": authorID})
}

// mention -> assign: recent mention tasks fold into the new assignment task.
func TestM994MentionThenAssignCoalesces(t *testing.T) {
	f := m994Setup(t, 994001)
	ctx := f.actorCtx(t)
	mention1 := m994Comment(t, f, "mention one", f.actorID)
	mention2 := m994Comment(t, f, "mention two", f.actorID)
	dbfx.Task(t, f.targetID, testutil.Cols{"issue_id": f.issueID, "runtime_id": f.targetRuntimeID, "trigger_comment_id": mention1})
	dbfx.Task(t, f.targetID, testutil.Cols{"issue_id": f.issueID, "runtime_id": f.targetRuntimeID, "trigger_comment_id": mention2})
	ids := testHandler.recentMentionCommentIDs(ctx, f.issueID, f.targetID, "")
	if len(ids) != 2 {
		t.Fatalf("recent mention comments = %d, want 2", len(ids))
	}
	var logs bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelInfo})))
	t.Cleanup(func() { slog.SetDefault(prev) })
	assignTask := dbfx.Task(t, f.targetID, testutil.Cols{"issue_id": f.issueID, "runtime_id": f.targetRuntimeID})
	testHandler.foldMentionCommentsIntoTask(ctx, util.MustParseUUID(assignTask), f.issue, util.MustParseUUID(f.targetID), ids, pgtype.UUID{})
	if got := m994QueuedCount(t, f); got != 1 {
		t.Fatalf("queued tasks after mention->assign = %d, want 1; logs: %s", got, logs.String())
	}
	var primary string
	var folded []string
	if err := testPool.QueryRow(context.Background(), "SELECT trigger_comment_id::text, coalesced_comment_ids::text[] FROM agent_task_queue WHERE id = $1", assignTask).Scan(&primary, &folded); err != nil {
		t.Fatalf("load surviving task: %v", err)
	}
	// recentMentionCommentIDs returns newest-first, so the latest mention is
	// the primary trigger and the earlier one is folded into the context.
	if primary != mention2 {
		t.Fatalf("trigger comment = %s, want %s", primary, mention2)
	}
	if len(folded) != 1 || folded[0] != mention1 {
		t.Fatalf("coalesced comments = %v, want [%s]", folded, mention1)
	}
	if !strings.Contains(logs.String(), "M-994 coalesced mention comments into assignment task") ||
		!strings.Contains(logs.String(), "window_seconds=30") {
		t.Fatalf("missing structured coalesce log: %s", logs.String())
	}
}

// assign -> mention: a comment coalesces into the recent assignment task.
func TestM994AssignThenMentionCoalesces(t *testing.T) {
	f := m994Setup(t, 994002)
	ctx := f.actorCtx(t)
	assignTask := dbfx.Task(t, f.targetID, testutil.Cols{"issue_id": f.issueID, "runtime_id": f.targetRuntimeID})
	if got := testHandler.recentAssignmentTask(ctx, f.issueID, f.targetID, ""); got != assignTask {
		t.Fatalf("recent assignment task = %s, want %s", got, assignTask)
	}
	mention := m994Comment(t, f, "assign then mention", f.actorID)
	trigger := commentAgentTrigger{Agent: db.Agent{ID: util.MustParseUUID(f.targetID)}, Source: commentTriggerSourceMentionAgent}
	status, _, err := testHandler.enqueueSingleCommentTriggerWithOutcome(ctx, f.issue, db.CommentDeliveryObligation{CommentID: util.MustParseUUID(mention)}, trigger)
	if err != nil {
		t.Fatalf("enqueue mention trigger: %v", err)
	}
	if status != DispatchCoalesced {
		t.Fatalf("enqueue status = %s, want %s", status, DispatchCoalesced)
	}
	if got := m994QueuedCount(t, f); got != 1 {
		t.Fatalf("queued tasks after assign->mention = %d, want 1", got)
	}
	var primary string
	if err := testPool.QueryRow(context.Background(), "SELECT trigger_comment_id::text FROM agent_task_queue WHERE id = $1", assignTask).Scan(&primary); err != nil {
		t.Fatalf("load task: %v", err)
	}
	if primary != mention {
		t.Fatalf("trigger comment = %s, want %s", primary, mention)
	}
}

// A mention older than the 30s window must not fold into the assignment.
func TestM994GapOver30sDoesNotCoalesce(t *testing.T) {
	f := m994Setup(t, 994003)
	ctx := f.actorCtx(t)
	oldComment := m994Comment(t, f, "stale mention", f.actorID)
	dbfx.Task(t, f.targetID, testutil.Cols{
		"issue_id": f.issueID, "runtime_id": f.targetRuntimeID, "trigger_comment_id": oldComment,
		"created_at": testutil.Raw("now() - interval '31 seconds'"),
	})
	if ids := testHandler.recentMentionCommentIDs(ctx, f.issueID, f.targetID, ""); len(ids) != 0 {
		t.Fatalf("recent mention comments = %d, want 0 for a >30s gap", len(ids))
	}
	assignTask := dbfx.Task(t, f.targetID, testutil.Cols{"issue_id": f.issueID, "runtime_id": f.targetRuntimeID})
	testHandler.foldMentionCommentsIntoTask(ctx, util.MustParseUUID(assignTask), f.issue, util.MustParseUUID(f.targetID), nil, pgtype.UUID{})
	if got := m994QueuedCount(t, f); got != 2 {
		t.Fatalf("queued tasks for a >30s gap = %d, want 2", got)
	}
}

// Only queued tasks may be folded (migration 150 forbids folding started tasks).
func TestM994DoesNotFoldDispatchedTask(t *testing.T) {
	f := m994Setup(t, 994004)
	comment := m994Comment(t, f, "dispatched mention", f.actorID)
	dbfx.Task(t, f.targetID, testutil.Cols{
		"issue_id": f.issueID, "runtime_id": f.targetRuntimeID, "trigger_comment_id": comment, "status": "dispatched",
	})
	if ids := testHandler.recentMentionCommentIDs(context.Background(), f.issueID, f.targetID, ""); len(ids) != 0 {
		t.Fatalf("recent mention comments = %d, want 0 for a dispatched task", len(ids))
	}
	if got := testHandler.recentAssignmentTask(context.Background(), f.issueID, f.targetID, ""); got != "" {
		t.Fatalf("recent assignment task = %s, want empty for a dispatched task", got)
	}
}

// A member actor has no task run in context, so nothing is coalesced.
func TestM994MemberActorDoesNotCoalesce(t *testing.T) {
	f := m994Setup(t, 994005)
	dbfx.Task(t, f.targetID, testutil.Cols{"issue_id": f.issueID, "runtime_id": f.targetRuntimeID})
	mention := m994Comment(t, f, "member mention", "")
	agent, err := testHandler.Queries.GetAgent(context.Background(), util.MustParseUUID(f.targetID))
	if err != nil {
		t.Fatalf("load target agent: %v", err)
	}
	comment, err := testHandler.Queries.GetComment(context.Background(), util.MustParseUUID(mention))
	if err != nil {
		t.Fatalf("load mention: %v", err)
	}
	// Enqueue the way CreateComment does: accepted input is persisted first.
	status, reason := testHandler.resolveCommentTriggerEnqueue(context.Background(), f.issue,
		commentAgentTrigger{Agent: agent, Source: commentTriggerSourceMentionAgent},
		commentDeliverySource{Comment: comment, ActorType: comment.AuthorType, ActorID: uuidToString(comment.AuthorID), OriginatorUserID: uuidToString(comment.AuthorID)})
	if status != DispatchQueued {
		t.Fatalf("member actor must queue its own run, got %s (%s)", status, reason)
	}
	if got := m994QueuedCount(t, f); got != 2 {
		t.Fatalf("queued tasks for member actor = %d, want 2", got)
	}
}
