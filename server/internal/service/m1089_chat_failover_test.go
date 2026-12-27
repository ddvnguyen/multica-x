package service

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/dbid"
	"github.com/multica-ai/multica/server/pkg/protocol"
	"github.com/multica-ai/multica/server/pkg/taskfailure"
)

func createRunningChatTierTask(t *testing.T, f *tierFailoverFixture, chatSessionID string, inputTaskID pgtype.UUID) db.AgentTaskQueue {
	t.Helper()
	ctx := context.Background()
	memberIDs := tierMemberIDsStr(t, f.tierA)
	var memberID pgtype.UUID
	if len(memberIDs) > 0 {
		memberID = util.MustParseUUID(memberIDs[0])
	}
	task, err := f.q.CreateChatTask(ctx, db.CreateChatTaskParams{
		ID:              dbid.NewV7(),
		AgentID:         util.MustParseUUID(f.agentID),
		RuntimeID:       util.MustParseUUID(f.rtA),
		TierID:          util.MustParseUUID(f.tierA),
		TierMemberID:    memberID,
		TierExplicit:    pgtype.Bool{Bool: false, Valid: true},
		Priority:        0,
		ChatSessionID:   util.MustParseUUID(chatSessionID),
		ChatInputTaskID: inputTaskID,
	})
	if err != nil {
		t.Fatalf("create chat task: %v", err)
	}
	if _, err := f.pool.Exec(ctx, `UPDATE agent_task_queue SET status = 'running', started_at = now() WHERE id = $1`, task.ID); err != nil {
		t.Fatalf("mark chat task running: %v", err)
	}
	return task
}

func countChatAssistantMessages(t *testing.T, f *tierFailoverFixture, chatSessionID string) int {
	t.Helper()
	var n int
	if err := f.pool.QueryRow(context.Background(),
		`SELECT count(*) FROM chat_message WHERE chat_session_id = $1::uuid AND role = 'assistant'`,
		chatSessionID,
	).Scan(&n); err != nil {
		t.Fatalf("count assistant chat messages: %v", err)
	}
	return n
}

func listSessionTasks(t *testing.T, f *tierFailoverFixture, chatSessionID string) []db.AgentTaskQueue {
	t.Helper()
	ctx := context.Background()
	rows, err := f.pool.Query(ctx,
		`SELECT id FROM agent_task_queue WHERE chat_session_id = $1::uuid ORDER BY created_at`,
		chatSessionID,
	)
	if err != nil {
		t.Fatalf("list session tasks: %v", err)
	}
	defer rows.Close()
	var ids []pgtype.UUID
	for rows.Next() {
		var id pgtype.UUID
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	out := make([]db.AgentTaskQueue, 0, len(ids))
	for _, id := range ids {
		task, err := f.q.GetAgentTask(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, task)
	}
	return out
}

func TestM1089ChatFailoverInheritsInput(t *testing.T) {
	f := newTierFailoverFixture(t)
	ctx := context.Background()
	chatSessionID := f.fx.ChatSession(t, f.agentID)
	explicitInputID := dbid.NewV7()
	failed := createRunningChatTierTask(t, f, chatSessionID, explicitInputID)

	if _, _, err := f.svc.failTaskWithTransition(ctx, failed.ID, protocol.TaskFailRequest{
		Error:              tierFailoverQuotaMsg(),
		FailureReason:      taskfailure.ReasonAgentProviderQuotaLimit.String(),
		NoToolCallsStarted: true,
		OutputBytes:        0,
	}, nil); err != nil {
		t.Fatalf("failTaskWithTransition: %v", err)
	}

	tasks := listSessionTasks(t, f, chatSessionID)
	if len(tasks) != 2 {
		t.Fatalf("got %d session tasks, want 2 (failed + failover replacement)", len(tasks))
	}
	repl := tasks[1]
	if !repl.ChatInputTaskID.Valid || repl.ChatInputTaskID != explicitInputID {
		t.Fatalf("replacement chat_input_task_id = %v, want %v", repl.ChatInputTaskID, explicitInputID)
	}
	if util.UUIDToString(repl.TierID) != f.tierB {
		t.Fatalf("replacement tier_id = %s, want tierB %s", util.UUIDToString(repl.TierID), f.tierB)
	}
	if got := countChatAssistantMessages(t, f, chatSessionID); got != 0 {
		t.Fatalf("assistant error messages written = %d, want 0 after successful failover", got)
	}
}

func TestM1089ChatFailoverNullInputUsesOwnerID(t *testing.T) {
	f := newTierFailoverFixture(t)
	ctx := context.Background()
	chatSessionID := f.fx.ChatSession(t, f.agentID)
	failed := createRunningChatTierTask(t, f, chatSessionID, pgtype.UUID{})

	if _, _, err := f.svc.failTaskWithTransition(ctx, failed.ID, protocol.TaskFailRequest{
		Error:              tierFailoverQuotaMsg(),
		FailureReason:      taskfailure.ReasonAgentProviderQuotaLimit.String(),
		NoToolCallsStarted: true,
		OutputBytes:        0,
	}, nil); err != nil {
		t.Fatalf("failTaskWithTransition: %v", err)
	}

	tasks := listSessionTasks(t, f, chatSessionID)
	if len(tasks) != 2 {
		t.Fatalf("got %d session tasks, want 2 (failed + failover replacement)", len(tasks))
	}
	repl := tasks[1]
	if !repl.ChatInputTaskID.Valid || repl.ChatInputTaskID != failed.ID {
		t.Fatalf("replacement chat_input_task_id = %v, want failed task id %v", repl.ChatInputTaskID, failed.ID)
	}
	if got := countChatAssistantMessages(t, f, chatSessionID); got != 0 {
		t.Fatalf("assistant error messages written = %d, want 0 after successful failover", got)
	}
}

func TestM1089ChatFailoverNonZeroOutputDoesNotFailOver(t *testing.T) {
	f := newTierFailoverFixture(t)
	ctx := context.Background()
	chatSessionID := f.fx.ChatSession(t, f.agentID)
	failed := createRunningChatTierTask(t, f, chatSessionID, pgtype.UUID{})

	if _, _, err := f.svc.failTaskWithTransition(ctx, failed.ID, protocol.TaskFailRequest{
		Error:              tierFailoverQuotaMsg(),
		FailureReason:      taskfailure.ReasonAgentProviderQuotaLimit.String(),
		NoToolCallsStarted: false,
		OutputBytes:        42,
	}, nil); err != nil {
		t.Fatalf("failTaskWithTransition: %v", err)
	}

	tasks := listSessionTasks(t, f, chatSessionID)
	if len(tasks) != 1 {
		t.Fatalf("got %d session tasks, want 1 (no failover for non-zero output)", len(tasks))
	}
	if got := countChatAssistantMessages(t, f, chatSessionID); got != 1 {
		t.Fatalf("assistant error messages written = %d, want 1 when failover is skipped", got)
	}
}

func tierMemberIDsStr(t *testing.T, tierID string) []string {
	t.Helper()
	rows, err := sharedTestPool(t).Query(context.Background(),
		`SELECT id FROM model_tier_member WHERE tier_id = $1::uuid ORDER BY position`, tierID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	return ids
}

