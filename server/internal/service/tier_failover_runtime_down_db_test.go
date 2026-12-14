package service

// M-853: runtime-down failover through the sweeper/startup-recovery batch path.
//
// The unit tests pin the decision tables; these drive the real path —
// terminateTasksInTx (cooldown arming) → HandleFailedTasks (retry skip,
// failover, stuck-issue reset) — because the defect was the batch path doing
// neither: ExpireStaleQueuedTasks is the only producer of queued_expired and
// FailTasksForOfflineRuntimes / RecoverOrphanedTasksForRuntime are the primary
// paths for runtime_offline / runtime_recovery.

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/multica-ai/multica/server/internal/testutil"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/taskfailure"
)

// offlineRuntime marks a runtime offline with a stale heartbeat, past any
// reconnect grace.
func (f *tierFailoverFixture) offlineRuntime(t *testing.T, rtID string) {
	t.Helper()
	if _, err := f.pool.Exec(context.Background(),
		`UPDATE agent_runtime SET status = 'offline', last_seen_at = now() - interval '2 hours', updated_at = now() - interval '2 hours' WHERE id = $1`, rtID); err != nil {
		t.Fatalf("mark runtime offline: %v", err)
	}
}

// staleHeartbeat ages a runtime's heartbeat without taking it offline, for
// the queued-expiry path which reads heartbeat age directly.
func (f *tierFailoverFixture) staleHeartbeat(t *testing.T, rtID string) {
	t.Helper()
	if _, err := f.pool.Exec(context.Background(),
		`UPDATE agent_runtime SET last_seen_at = now() - interval '2 hours', updated_at = now() - interval '2 hours' WHERE id = $1`, rtID); err != nil {
		t.Fatalf("stale heartbeat: %v", err)
	}
}

// backdateTask ages a task's queue wait past any reconnect grace.
func (f *tierFailoverFixture) backdateTask(t *testing.T, taskID pgtype.UUID) {
	t.Helper()
	if _, err := f.pool.Exec(context.Background(),
		`UPDATE agent_task_queue SET created_at = now() - interval '2 hours' WHERE id = $1`, taskID); err != nil {
		t.Fatalf("backdate task: %v", err)
	}
}

func (f *tierFailoverFixture) setIssueInProgress(t *testing.T) {
	t.Helper()
	if _, err := f.pool.Exec(context.Background(),
		`UPDATE issue SET status = 'in_progress' WHERE id = $1`, f.issueID); err != nil {
		t.Fatalf("set issue in_progress: %v", err)
	}
}

func (f *tierFailoverFixture) issueStatus(t *testing.T) string {
	t.Helper()
	var status string
	if err := f.pool.QueryRow(context.Background(),
		`SELECT status FROM issue WHERE id = $1`, f.issueID).Scan(&status); err != nil {
		t.Fatalf("read issue status: %v", err)
	}
	return status
}

// failoverStamp reads the M-853 context stamp off a replacement row.
func (f *tierFailoverFixture) failoverStamp(t *testing.T, replacement db.AgentTaskQueue) (from map[string]string, ofTask string) {
	t.Helper()
	var decoded struct {
		From     map[string]string `json:"failover_from"`
		OfTaskID string            `json:"failover_of_task_id"`
	}
	if err := json.Unmarshal(replacement.Context, &decoded); err != nil {
		t.Fatalf("replacement context is not JSON: %v", err)
	}
	return decoded.From, decoded.OfTaskID
}

// assertShortCooldown pins the M-853 short-cooldown-only property: the failed
// member cools for DefaultTierCooldown (15m), never the long reset horizon.
func (f *tierFailoverFixture) assertShortCooldown(t *testing.T, tierID string) {
	t.Helper()
	until := f.tierCooldownUntil(t, tierID)
	if !until.Valid {
		t.Fatal("tier cooldown was not armed")
	}
	if window := time.Until(until.Time); window <= 0 || window > 30*time.Minute {
		t.Fatalf("tier cooldown window = %s, want the short ~15m default", window)
	}
}

// assertFailoverReplacement checks the single replacement run the batch path
// must produce: exactly one runnable run, on the next tier, stamped with the
// failed member and reason.
func (f *tierFailoverFixture) assertFailoverReplacement(t *testing.T, failedID pgtype.UUID, wantTier, wantRuntime, wantTierName, wantReason string) db.AgentTaskQueue {
	t.Helper()
	queued := f.queuedTasks(t)
	if len(queued) != 1 {
		t.Fatalf("runnable runs after batch failover = %d, want exactly 1", len(queued))
	}
	replacement := queued[0]
	if got := util.UUIDToString(replacement.TierID); got != wantTier {
		t.Fatalf("replacement tier = %s, want %s", got, wantTier)
	}
	if got := util.UUIDToString(replacement.RuntimeID); got != wantRuntime {
		t.Fatalf("replacement runtime = %s, want %s", got, wantRuntime)
	}
	if replacement.TierExplicit {
		t.Fatal("a failover must not stamp the replacement as an explicit pick")
	}
	from, ofTask := f.failoverStamp(t, replacement)
	if ofTask != util.UUIDToString(failedID) {
		t.Fatalf("failover_of_task_id = %q, want %s", ofTask, util.UUIDToString(failedID))
	}
	if from["tier_name"] != wantTierName || from["reason"] != wantReason {
		t.Fatalf("failover_from = %v, want tier_name=%s reason=%s", from, wantTierName, wantReason)
	}
	if from["tier_id"] == "" || from["runtime_id"] == "" {
		t.Fatalf("failover_from must carry tier_id and runtime_id, got %v", from)
	}
	return replacement
}

// TestRuntimeDownFailover_OfflineSweeperFailsOver is the blocker-2 acceptance
// case: a running tier-A run whose runtime goes offline is failed by
// FailTasksForOfflineRuntimes and failed over by HandleFailedTasks — one
// replacement on tier B, short cooldown only, no same-runtime retry, and the
// in_progress issue does not flap to todo.
func TestRuntimeDownFailover_OfflineSweeperFailsOver(t *testing.T) {
	f := newTierFailoverFixture(t)
	ctx := context.Background()
	wantReason := taskfailure.ReasonRuntimeOffline.String()

	first, err := f.svc.EnqueueTaskForIssue(ctx, f.issue)
	if err != nil {
		t.Fatalf("enqueue: %v", err)
	}
	if got := util.UUIDToString(first.TierID); got != f.tierA {
		t.Fatalf("precondition: first run on tier %s, want idx-0 tier %s", got, f.tierA)
	}
	f.runTask(t, first.ID)
	f.setIssueInProgress(t)
	f.offlineRuntime(t, f.rtA)

	failed, err := f.svc.FailTasksForOfflineRuntimes(ctx, db.FailTasksForOfflineRuntimesParams{
		ReconnectGraceSecs: 60,
		MaxPerTick:         10,
	})
	if err != nil {
		t.Fatalf("offline sweep: %v", err)
	}
	if len(failed) != 1 {
		t.Fatalf("offline sweep failed %d tasks, want 1", len(failed))
	}
	if failed[0].FailureReason.String != wantReason {
		t.Fatalf("sweeper reason = %q, want %q", failed[0].FailureReason.String, wantReason)
	}

	if retried := f.svc.HandleFailedTasks(ctx, failed); retried != 0 {
		t.Fatalf("HandleFailedTasks retried %d, want 0 (failover, not same-runtime retry)", retried)
	}

	f.assertFailoverReplacement(t, first.ID, f.tierB, f.rtB, "failover-tier-a", wantReason)
	f.assertShortCooldown(t, f.tierA)
	if got := f.issueStatus(t); got != "in_progress" {
		t.Fatalf("issue status = %q after failover, want in_progress (no flap)", got)
	}
}

// TestRuntimeDownFailover_RecoverySweeperFailsOver covers the daemon-restart
// path: RecoverOrphanedTasksForRuntime fails the run as runtime_recovery and
// HandleFailedTasks fails it over.
func TestRuntimeDownFailover_RecoverySweeperFailsOver(t *testing.T) {
	f := newTierFailoverFixture(t)
	ctx := context.Background()
	wantReason := taskfailure.ReasonRuntimeRecovery.String()

	first, err := f.svc.EnqueueTaskForIssue(ctx, f.issue)
	if err != nil {
		t.Fatalf("enqueue: %v", err)
	}
	f.runTask(t, first.ID)
	f.setIssueInProgress(t)

	failed, err := f.svc.RecoverOrphanedTasksForRuntime(ctx, util.MustParseUUID(f.rtA))
	if err != nil {
		t.Fatalf("orphan recovery: %v", err)
	}
	if len(failed) != 1 {
		t.Fatalf("orphan recovery failed %d tasks, want 1", len(failed))
	}
	if failed[0].FailureReason.String != wantReason {
		t.Fatalf("recovery reason = %q, want %q", failed[0].FailureReason.String, wantReason)
	}

	if retried := f.svc.HandleFailedTasks(ctx, failed); retried != 0 {
		t.Fatalf("HandleFailedTasks retried %d, want 0 (failover, not same-runtime retry)", retried)
	}

	f.assertFailoverReplacement(t, first.ID, f.tierB, f.rtB, "failover-tier-a", wantReason)
	f.assertShortCooldown(t, f.tierA)
	if got := f.issueStatus(t); got != "in_progress" {
		t.Fatalf("issue status = %q after failover, want in_progress (no flap)", got)
	}
}

// TestRuntimeDownFailover_QueuedExpiryFailsOver covers the only producer of
// queued_expired: ExpireStaleQueuedTasks fails the long-queued tier-A run and
// HandleFailedTasks fails it over instead of leaving it expired.
func TestRuntimeDownFailover_QueuedExpiryFailsOver(t *testing.T) {
	f := newTierFailoverFixture(t)
	ctx := context.Background()
	wantReason := taskfailure.ReasonQueuedExpired.String()

	first, err := f.svc.EnqueueTaskForIssue(ctx, f.issue)
	if err != nil {
		t.Fatalf("enqueue: %v", err)
	}
	// The expiry victim CTE skips wakeup-fired rows; the fixture enqueue
	// carries no wakeup, and clearing the context pins that precondition.
	if _, err := f.pool.Exec(ctx,
		`UPDATE agent_task_queue SET context = '{}' WHERE id = $1`, first.ID); err != nil {
		t.Fatalf("clear task context: %v", err)
	}
	f.backdateTask(t, first.ID)
	f.staleHeartbeat(t, f.rtA)
	f.setIssueInProgress(t)

	failed, err := f.svc.ExpireStaleQueuedTasks(ctx, db.ExpireStaleQueuedTasksParams{
		ReconnectGraceSecs: 60,
		MaxPerTick:         10,
	})
	if err != nil {
		t.Fatalf("queue expiry: %v", err)
	}
	if len(failed) != 1 {
		t.Fatalf("queue expiry failed %d tasks, want 1", len(failed))
	}
	if failed[0].FailureReason.String != wantReason {
		t.Fatalf("expiry reason = %q, want %q", failed[0].FailureReason.String, wantReason)
	}

	if retried := f.svc.HandleFailedTasks(ctx, failed); retried != 0 {
		t.Fatalf("HandleFailedTasks retried %d, want 0 (failover, not same-runtime retry)", retried)
	}

	f.assertFailoverReplacement(t, first.ID, f.tierB, f.rtB, "failover-tier-a", wantReason)
	f.assertShortCooldown(t, f.tierA)
	if got := f.issueStatus(t); got != "in_progress" {
		t.Fatalf("issue status = %q after failover, want in_progress (no flap)", got)
	}
}

// TestRuntimeDownFailover_NoCapacityEndsChain pins the bound on the batch
// path: with every other member cooling, the runtime-down failure ends the
// chain — no replacement run, and the stuck issue still resets to todo.
func TestRuntimeDownFailover_NoCapacityEndsChain(t *testing.T) {
	f := newTierFailoverFixture(t)
	ctx := context.Background()

	first, err := f.svc.EnqueueTaskForIssue(ctx, f.issue)
	if err != nil {
		t.Fatalf("enqueue: %v", err)
	}
	if err := f.q.SetModelTierCooldown(ctx, db.SetModelTierCooldownParams{
		ID:            util.MustParseUUID(f.tierB),
		CooldownUntil: pgtype.Timestamptz{Time: time.Now().Add(time.Hour), Valid: true},
	}); err != nil {
		t.Fatalf("pre-cool tier B: %v", err)
	}
	f.runTask(t, first.ID)
	f.setIssueInProgress(t)
	f.offlineRuntime(t, f.rtA)

	failed, err := f.svc.FailTasksForOfflineRuntimes(ctx, db.FailTasksForOfflineRuntimesParams{
		ReconnectGraceSecs: 60,
		MaxPerTick:         10,
	})
	if err != nil {
		t.Fatalf("offline sweep: %v", err)
	}
	if len(failed) != 1 {
		t.Fatalf("offline sweep failed %d tasks, want 1", len(failed))
	}
	f.svc.HandleFailedTasks(ctx, failed)

	if queued := f.queuedTasks(t); len(queued) != 0 {
		t.Fatalf("no-eligible-member produced %d run(s), want none", len(queued))
	}
	if got := f.issueStatus(t); got != "todo" {
		t.Fatalf("issue status = %q with no successor, want todo", got)
	}
}

// TestRuntimeDownFailover_PlainAgentKeepsRetry pins non-tier preservation on
// the batch path: a plain agent's runtime-offline failure still auto-retries
// on the same runtime and never fails over.
func TestRuntimeDownFailover_PlainAgentKeepsRetry(t *testing.T) {
	f := newTierFailoverFixture(t)
	ctx := context.Background()

	plainID := f.fx.Agent(t, "failover plain agent", f.rtA)
	plainIssueID := f.fx.Issue(t, "failover plain issue", testutil.Cols{
		"assignee_type": "agent",
		"assignee_id":   plainID,
	})
	plainIssue, err := f.q.GetIssue(ctx, util.MustParseUUID(plainIssueID))
	if err != nil {
		t.Fatalf("load plain issue: %v", err)
	}
	first, err := f.svc.EnqueueTaskForIssue(ctx, plainIssue)
	if err != nil {
		t.Fatalf("enqueue plain agent run: %v", err)
	}
	if first.TierID.Valid {
		t.Fatalf("precondition: a plain agent run carries no tier, got %s", util.UUIDToString(first.TierID))
	}
	f.runTask(t, first.ID)
	f.offlineRuntime(t, f.rtA)

	failed, err := f.svc.FailTasksForOfflineRuntimes(ctx, db.FailTasksForOfflineRuntimesParams{
		ReconnectGraceSecs: 60,
		MaxPerTick:         10,
	})
	if err != nil {
		t.Fatalf("offline sweep: %v", err)
	}
	if len(failed) != 1 {
		t.Fatalf("offline sweep failed %d tasks, want 1", len(failed))
	}

	if retried := f.svc.HandleFailedTasks(ctx, failed); retried != 1 {
		t.Fatalf("HandleFailedTasks retried %d, want 1 (plain agent keeps the retry path)", retried)
	}

	var live int
	if err := f.pool.QueryRow(ctx,
		`SELECT count(*) FROM agent_task_queue WHERE issue_id = $1 AND status <> 'failed'`,
		plainIssueID).Scan(&live); err != nil {
		t.Fatalf("count live runs: %v", err)
	}
	if live != 1 {
		t.Fatalf("live runs after plain retry = %d, want exactly the retry child", live)
	}
	var parentID string
	var taskCtx []byte
	if err := f.pool.QueryRow(ctx,
		`SELECT parent_task_id::text, context FROM agent_task_queue WHERE issue_id = $1 AND status <> 'failed'`,
		plainIssueID).Scan(&parentID, &taskCtx); err != nil {
		t.Fatalf("load retry child: %v", err)
	}
	if parentID != util.UUIDToString(first.ID) {
		t.Fatalf("retry child parent = %s, want the failed run %s", parentID, util.UUIDToString(first.ID))
	}
	var decoded map[string]any
	if len(taskCtx) > 0 {
		if err := json.Unmarshal(taskCtx, &decoded); err != nil {
			t.Fatalf("retry child context is not JSON: %v", err)
		}
	}
	if _, ok := decoded["failover_from"]; ok {
		t.Fatal("plain agent retry must not carry a failover stamp")
	}
}

// TestRuntimeDownFailover_TieredChatKeepsRetry pins tiered-chat preservation
// on the batch path: a chat turn has no issue for a failover replacement to
// attach to, so its runtime-down failure keeps the same-runtime retry and
// never fails over.
func TestRuntimeDownFailover_TieredChatKeepsRetry(t *testing.T) {
	f := newTierFailoverFixture(t)
	ctx := context.Background()

	sessID := f.fx.ChatSession(t, f.agentID)
	chatID := f.fx.Task(t, f.agentID, testutil.Cols{
		"status":          "failed",
		"completed_at":    testutil.Raw("now()"),
		"error":           "daemon restarted while task was in flight",
		"failure_reason":  "runtime_recovery",
		"chat_session_id": sessID,
		"tier_id":         f.tierA,
		"attempt":         1,
		"max_attempts":    2,
	})
	chat, err := f.q.GetAgentTask(ctx, util.MustParseUUID(chatID))
	if err != nil {
		t.Fatalf("load chat task: %v", err)
	}

	if retried := f.svc.HandleFailedTasks(ctx, []db.AgentTaskQueue{chat}); retried != 1 {
		t.Fatalf("HandleFailedTasks retried %d, want 1 (tiered chat keeps the retry path)", retried)
	}

	rows, err := f.pool.Query(ctx,
		`SELECT id::text, parent_task_id::text, context FROM agent_task_queue WHERE chat_session_id = $1 AND status <> 'failed'`, sessID)
	if err != nil {
		t.Fatalf("list chat successors: %v", err)
	}
	defer rows.Close()
	var count int
	for rows.Next() {
		var id, parentID string
		var taskCtx []byte
		if err := rows.Scan(&id, &parentID, &taskCtx); err != nil {
			t.Fatalf("scan chat successor: %v", err)
		}
		count++
		if parentID != util.UUIDToString(chat.ID) {
			t.Fatalf("chat successor parent = %s, want the failed turn %s", parentID, util.UUIDToString(chat.ID))
		}
		var decoded map[string]any
		if len(taskCtx) > 0 {
			if err := json.Unmarshal(taskCtx, &decoded); err != nil {
				t.Fatalf("chat successor context is not JSON: %v", err)
			}
		}
		if _, ok := decoded["failover_from"]; ok {
			t.Fatal("tiered chat retry must not carry a failover stamp")
		}
	}
	rows.Close()
	if count != 1 {
		t.Fatalf("chat successors = %d, want exactly the retry child", count)
	}
}
