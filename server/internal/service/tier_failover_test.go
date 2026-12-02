package service

// M-695: tier failover on a provider quota/capacity refusal.
//
// The decision guards are pure and tested as a table. The behaviour tests drive
// the real path — enqueue, fail with a provider refusal, then read what the
// queue actually holds — because the defect was a missing re-dispatch, which
// only a queue read can show.

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/multica-ai/multica/server/internal/testutil"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/taskfailure"
)

const tierFailoverQuotaMsg = "You've hit your weekly limit · resets 5am (Asia/Ho_Chi_Minh)"

// tierFailoverFixture is a workspace with two auto-pick tiers (idx 0 on rtA, idx
// 1 on rtB) and an agent that selects both, plus one assigned issue.
type tierFailoverFixture struct {
	svc         *TaskService
	q           *db.Queries
	pool        *pgxpool.Pool
	fx          *testutil.Fixture
	agentID     string
	issueID     string
	issue       db.Issue
	agent       db.Agent
	rtA, rtB    string
	tierA       string
	tierB       string
	workspaceID string
}

func newTierFailoverFixture(t *testing.T) *tierFailoverFixture {
	t.Helper()
	ctx := context.Background()
	pool := sharedTestPool(t)
	f := &tierFailoverFixture{pool: pool, q: db.New(pool)}
	f.fx = testutil.New(pool, "", "")
	f.fx.UserID = f.fx.User(t, "failover tester", "tier-failover-"+time.Now().Format("150405.000000000")+"@multica.test")
	f.fx.WorkspaceID = f.fx.Workspace(t, "failover ws", "failover-ws-"+time.Now().Format("150405.000000000"))
	f.workspaceID = f.fx.WorkspaceID
	f.fx.Member(t, f.fx.WorkspaceID, f.fx.UserID, "owner")

	f.rtA = f.fx.Runtime(t, "failover rt A")
	f.rtB = f.fx.Runtime(t, "failover rt B")

	tA, err := f.q.CreateModelTier(ctx, db.CreateModelTierParams{
		WorkspaceID:   util.MustParseUUID(f.workspaceID),
		Name:          "failover-tier-a",
		Idx:           0,
		RuntimeID:     util.MustParseUUID(f.rtA),
		Provider:      "codebuddy",
		Model:         "model-a",
		ProviderSlots: 99,
		Enabled:       true,
	})
	if err != nil {
		t.Fatalf("create tier A: %v", err)
	}
	tB, err := f.q.CreateModelTier(ctx, db.CreateModelTierParams{
		WorkspaceID:   util.MustParseUUID(f.workspaceID),
		Name:          "failover-tier-b",
		Idx:           1,
		RuntimeID:     util.MustParseUUID(f.rtB),
		Provider:      "codebuddy",
		Model:         "model-b",
		ProviderSlots: 99,
		Enabled:       true,
	})
	if err != nil {
		t.Fatalf("create tier B: %v", err)
	}
	f.tierA, f.tierB = util.UUIDToString(tA.ID), util.UUIDToString(tB.ID)

	f.agentID = f.fx.Agent(t, "failover agent", f.rtA)
	agentUUID := util.MustParseUUID(f.agentID)
	if _, err := f.q.SetAgentTiers(ctx, agentUUID); err != nil {
		t.Fatalf("clear agent tiers: %v", err)
	}
	for _, tierID := range []pgtype.UUID{tA.ID, tB.ID} {
		if _, err := f.q.AddAgentTier(ctx, db.AddAgentTierParams{AgentID: agentUUID, TierID: tierID}); err != nil {
			t.Fatalf("add agent tier: %v", err)
		}
	}
	agent, err := f.q.UpdateAgent(ctx, db.UpdateAgentParams{
		ID:       agentUUID,
		UseTiers: pgtype.Bool{Bool: true, Valid: true},
	})
	if err != nil {
		t.Fatalf("enable use_tiers: %v", err)
	}
	f.agent = agent

	f.issueID = f.fx.Issue(t, "failover issue", testutil.Cols{
		"assignee_type": "agent",
		"assignee_id":   f.agentID,
	})
	f.issue = f.fxLoadIssue(t)
	f.svc = newTierTestService(pool, f.q)
	return f
}

func (f *tierFailoverFixture) fxLoadIssue(t *testing.T) db.Issue {
	t.Helper()
	issue, err := f.q.GetIssue(context.Background(), util.MustParseUUID(f.issueID))
	if err != nil {
		t.Fatalf("load issue: %v", err)
	}
	return issue
}

// runTask flips the queued row to running, which is the state a daemon reports
// a failure from.
func (f *tierFailoverFixture) runTask(t *testing.T, taskID pgtype.UUID) {
	t.Helper()
	if _, err := f.pool.Exec(context.Background(),
		`UPDATE agent_task_queue SET status = 'running' WHERE id = $1`, taskID); err != nil {
		t.Fatalf("mark running: %v", err)
	}
}

// failTask reports a failure for taskID and returns the stored failed row.
func (f *tierFailoverFixture) failTask(t *testing.T, taskID pgtype.UUID, msg, reason string) db.AgentTaskQueue {
	t.Helper()
	failed, err := f.svc.FailTask(context.Background(), taskID, msg, "", "", "", reason, false, "", "")
	if err != nil {
		t.Fatalf("FailTask: %v", err)
	}
	return *failed
}

// queuedTasks returns the runnable rows for this issue, oldest first.
func (f *tierFailoverFixture) queuedTasks(t *testing.T) []db.AgentTaskQueue {
	t.Helper()
	rows, err := f.pool.Query(context.Background(), `
		SELECT id FROM agent_task_queue
		WHERE issue_id = $1 AND agent_id = $2 AND status IN ('queued', 'dispatched')
		ORDER BY created_at, id`, f.issueID, f.agentID)
	if err != nil {
		t.Fatalf("list runnable tasks: %v", err)
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatalf("scan task: %v", err)
		}
		ids = append(ids, id)
	}
	rows.Close()
	out := make([]db.AgentTaskQueue, 0, len(ids))
	for _, id := range ids {
		task, err := f.q.GetAgentTask(context.Background(), util.MustParseUUID(id))
		if err != nil {
			t.Fatalf("load task %s: %v", id, err)
		}
		out = append(out, task)
	}
	return out
}

func (f *tierFailoverFixture) tierCooldownUntil(t *testing.T, tierID string) pgtype.Timestamptz {
	t.Helper()
	var until pgtype.Timestamptz
	if err := f.pool.QueryRow(context.Background(),
		`SELECT cooldown_until FROM model_tier WHERE id = $1`, tierID).Scan(&until); err != nil {
		t.Fatalf("read tier cooldown: %v", err)
	}
	return until
}

// TestTierFailover_QuotaOnTierZeroRunsOnTierOne is the core acceptance case: a
// quota failure on the idx-0 tier produces exactly one run, on the next tier.
func TestTierFailover_QuotaOnTierZeroRunsOnTierOne(t *testing.T) {
	f := newTierFailoverFixture(t)
	ctx := context.Background()

	first, err := f.svc.EnqueueTaskForIssue(ctx, f.issue)
	if err != nil {
		t.Fatalf("enqueue: %v", err)
	}
	if got := util.UUIDToString(first.TierID); got != f.tierA {
		t.Fatalf("precondition: first run on tier %s, want idx-0 tier %s", got, f.tierA)
	}
	f.runTask(t, first.ID)
	f.failTask(t, first.ID, tierFailoverQuotaMsg, taskfailure.ReasonAgentProviderQuotaLimit.String())

	queued := f.queuedTasks(t)
	if len(queued) != 1 {
		t.Fatalf("runnable runs after failover = %d, want exactly 1", len(queued))
	}
	replacement := queued[0]
	if got := util.UUIDToString(replacement.TierID); got != f.tierB {
		t.Fatalf("replacement tier = %s, want the next tier %s", got, f.tierB)
	}
	if got := util.UUIDToString(replacement.RuntimeID); got != f.rtB {
		t.Fatalf("replacement runtime = %s, want tier B's runtime %s", got, f.rtB)
	}
	if replacement.TierExplicit {
		t.Fatal("a failover must not stamp the replacement as an explicit pick")
	}
	if !replacement.OriginatorUserID.Valid {
		t.Fatal("the replacement must keep the failed run's originator")
	}

	// The failed member is cooling for the provider's stated reset (05:00 +07),
	// not the blind 15 minutes.
	until := f.tierCooldownUntil(t, f.tierA)
	if !until.Valid {
		t.Fatal("tier A cooldown was not armed")
	}
	if window := time.Until(until.Time); window < 30*time.Minute {
		t.Fatalf("tier A cooldown window = %s, want the stated weekly reset", window)
	}
}

// TestTierFailover_ExplicitPickDoesNotFailOver pins decision 3: a named tier is
// the sender's instruction, never a fallback.
func TestTierFailover_ExplicitPickDoesNotFailOver(t *testing.T) {
	f := newTierFailoverFixture(t)
	ctx := context.Background()

	first, err := f.svc.EnqueueTaskForIssueWithTierHandoff(ctx, f.issue, "", pgtype.UUID{}, false,
		TierTriggerOverride{TierID: util.MustParseUUID(f.tierA)})
	if err != nil {
		t.Fatalf("explicit enqueue: %v", err)
	}
	if !first.TierExplicit {
		t.Fatal("precondition: an explicit pick must stamp tier_explicit")
	}
	f.runTask(t, first.ID)
	f.failTask(t, first.ID, tierFailoverQuotaMsg, taskfailure.ReasonAgentProviderQuotaLimit.String())

	if queued := f.queuedTasks(t); len(queued) != 0 {
		t.Fatalf("explicit pick produced %d replacement run(s), want none", len(queued))
	}
}

// TestTierFailover_PlainAgentDoesNotFailOver pins decision 3 for plain Agents:
// no tier set, no fallback.
func TestTierFailover_PlainAgentDoesNotFailOver(t *testing.T) {
	f := newTierFailoverFixture(t)
	ctx := context.Background()

	// A second agent on rtA that does not use tiers, with its own issue.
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
	if _, err := f.svc.FailTask(ctx, first.ID, tierFailoverQuotaMsg, "", "", "",
		taskfailure.ReasonAgentProviderQuotaLimit.String(), false, "", ""); err != nil {
		t.Fatalf("FailTask plain agent: %v", err)
	}

	var count int
	if err := f.pool.QueryRow(ctx, `
		SELECT count(*) FROM agent_task_queue
		WHERE issue_id = $1 AND status IN ('queued', 'dispatched')`, plainIssueID).Scan(&count); err != nil {
		t.Fatalf("count plain runs: %v", err)
	}
	if count != 0 {
		t.Fatalf("plain agent produced %d replacement run(s), want none", count)
	}
}

// TestTierFailover_NoEligibleMemberDoesNotEnqueue pins "no eligible member: no
// new run" — today's behaviour, unchanged.
func TestTierFailover_NoEligibleMemberDoesNotEnqueue(t *testing.T) {
	f := newTierFailoverFixture(t)
	ctx := context.Background()

	first, err := f.svc.EnqueueTaskForIssue(ctx, f.issue)
	if err != nil {
		t.Fatalf("enqueue: %v", err)
	}
	// The only other tier is already cooling, so the failure under test leaves
	// no eligible member behind.
	if err := f.q.SetModelTierCooldown(ctx, db.SetModelTierCooldownParams{
		ID:            util.MustParseUUID(f.tierB),
		CooldownUntil: pgtype.Timestamptz{Time: time.Now().Add(time.Hour), Valid: true},
	}); err != nil {
		t.Fatalf("pre-cool tier B: %v", err)
	}

	f.runTask(t, first.ID)
	f.failTask(t, first.ID, tierFailoverQuotaMsg, taskfailure.ReasonAgentProviderQuotaLimit.String())

	if queued := f.queuedTasks(t); len(queued) != 0 {
		t.Fatalf("no-eligible-member produced %d run(s), want none", len(queued))
	}
}

// TestTierFailover_ChainTerminates pins the bound: the replacement failing the
// same way ends the chain instead of looping.
func TestTierFailover_ChainTerminates(t *testing.T) {
	f := newTierFailoverFixture(t)
	ctx := context.Background()

	first, err := f.svc.EnqueueTaskForIssue(ctx, f.issue)
	if err != nil {
		t.Fatalf("enqueue: %v", err)
	}
	f.runTask(t, first.ID)
	f.failTask(t, first.ID, tierFailoverQuotaMsg, taskfailure.ReasonAgentProviderQuotaLimit.String())

	queued := f.queuedTasks(t)
	if len(queued) != 1 {
		t.Fatalf("first failover produced %d runs, want 1", len(queued))
	}
	second := queued[0]
	f.runTask(t, second.ID)
	f.failTask(t, second.ID, tierFailoverQuotaMsg, taskfailure.ReasonAgentProviderQuotaLimit.String())

	if queued := f.queuedTasks(t); len(queued) != 0 {
		t.Fatalf("the chain produced %d further run(s) after every member cooled, want none", len(queued))
	}
	var total int
	if err := f.pool.QueryRow(ctx,
		`SELECT count(*) FROM agent_task_queue WHERE issue_id = $1`, f.issueID).Scan(&total); err != nil {
		t.Fatalf("count runs: %v", err)
	}
	if total != 2 {
		t.Fatalf("total runs = %d, want exactly the original plus one failover", total)
	}
}

// TestTierFailover_ReplacementPassesWakeupClaim covers the wakeup case: a run a
// wakeup fired fails on quota, and its replacement must still be claimable.
//
// The replacement deliberately carries no wakeup context, so its claim is
// authorized as an ordinary derived tier run. That is what keeps it claimable
// after the wakeup is disabled or has spent its last fire — the state the failed
// run is already in here (its wakeup id does not resolve), which is exactly why
// copying the context would have produced a dead replacement.
func TestTierFailover_ReplacementPassesWakeupClaim(t *testing.T) {
	f := newTierFailoverFixture(t)
	ctx := context.Background()

	first, err := f.svc.EnqueueTaskForIssue(ctx, f.issue)
	if err != nil {
		t.Fatalf("enqueue: %v", err)
	}
	// Make the run look like a wakeup fire whose rule is gone.
	wakeupContext, err := json.Marshal(map[string]any{
		"wakeup_id":       util.UUIDToString(util.MustParseUUID("01a235c4-9928-7d04-8362-4c829966c9c6")),
		"wakeup_revision": 1,
	})
	if err != nil {
		t.Fatalf("marshal wakeup context: %v", err)
	}
	if _, err := f.pool.Exec(ctx,
		`UPDATE agent_task_queue SET context = $2::jsonb WHERE id = $1`, first.ID, wakeupContext); err != nil {
		t.Fatalf("stamp wakeup context: %v", err)
	}
	failed, err := f.q.GetAgentTask(ctx, first.ID)
	if err != nil {
		t.Fatalf("reload failed run: %v", err)
	}

	wakeupSvc := &IssueWakeupService{Tasks: f.svc}
	if cerr := wakeupSvc.CheckClaim(ctx, failed); cerr == nil {
		t.Fatal("precondition: the failed run's wakeup is gone, so its own claim must be refused")
	}

	f.runTask(t, first.ID)
	f.failTask(t, first.ID, tierFailoverQuotaMsg, taskfailure.ReasonAgentProviderQuotaLimit.String())

	queued := f.queuedTasks(t)
	if len(queued) != 1 {
		t.Fatalf("runnable runs after failover = %d, want exactly 1", len(queued))
	}
	replacement := queued[0]
	if err := wakeupSvc.CheckClaim(ctx, replacement); err != nil {
		t.Fatalf("replacement claim authorization = %v, want nil", err)
	}
}

// TestTierFailoverEligible pins the pure decision table.
func TestTierFailoverEligible(t *testing.T) {
	tiered := db.AgentTaskQueue{
		TierID: pgtype.UUID{Bytes: [16]byte{1}, Valid: true},
	}
	quota := taskfailure.ReasonAgentProviderQuotaLimit.String()
	capacity := taskfailure.ReasonAgentProviderCapacityOrRateLimit.String()

	cases := []struct {
		name    string
		task    db.AgentTaskQueue
		reason  string
		retried bool
		want    bool
	}{
		{name: "auto tier run on quota", task: tiered, reason: quota, want: true},
		{name: "auto tier run on capacity", task: tiered, reason: capacity, want: true},
		{
			name:   "explicit pick",
			task:   withTier(tiered, func(q *db.AgentTaskQueue) { q.TierExplicit = true }),
			reason: quota,
			want:   false,
		},
		{
			name:   "plain agent",
			task:   withTier(tiered, func(q *db.AgentTaskQueue) { q.TierID = pgtype.UUID{} }),
			reason: quota,
			want:   false,
		},
		{
			name:   "chat turn",
			task:   withTier(tiered, func(q *db.AgentTaskQueue) { q.ChatSessionID = pgtype.UUID{Bytes: [16]byte{2}, Valid: true} }),
			reason: quota,
			want:   false,
		},
		{
			name:   "autopilot run",
			task:   withTier(tiered, func(q *db.AgentTaskQueue) { q.AutopilotRunID = pgtype.UUID{Bytes: [16]byte{3}, Valid: true} }),
			reason: quota,
			want:   false,
		},
		{name: "a work failure is not a provider refusal", task: tiered, reason: taskfailure.ReasonTimeout.String(), want: false},
		{name: "auto-retry already made a child", task: tiered, reason: quota, retried: true, want: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := tierFailoverEligible(tc.task, tc.reason, tc.retried); got != tc.want {
				t.Fatalf("eligible = %v, want %v", got, tc.want)
			}
		})
	}
}

func withTier(task db.AgentTaskQueue, mutate func(*db.AgentTaskQueue)) db.AgentTaskQueue {
	mutate(&task)
	return task
}
