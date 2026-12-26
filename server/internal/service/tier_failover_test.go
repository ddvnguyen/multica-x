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
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/multica-ai/multica/server/internal/testutil"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/protocol"
	"github.com/multica-ai/multica/server/pkg/taskfailure"
)

func tierFailoverQuotaMsg() string {
	loc, err := time.LoadLocation("Asia/Ho_Chi_Minh")
	if err != nil {
		loc = time.FixedZone("UTC+7", 7*60*60)
	}
	// Two hours from now, rounded up to the next whole hour, so the parsed
	// reset is always comfortably in the future regardless of when the test runs.
	reset := time.Now().In(loc).Add(2 * time.Hour).Truncate(time.Hour).Add(time.Hour)
	hour := reset.Hour() % 12
	if hour == 0 {
		hour = 12
	}
	ampm := "am"
	if reset.Hour() >= 12 {
		ampm = "pm"
	}
	return fmt.Sprintf("You've hit your weekly limit · resets %d%s (Asia/Ho_Chi_Minh)", hour, ampm)
}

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
	f.failTask(t, first.ID, tierFailoverQuotaMsg(), taskfailure.ReasonAgentProviderQuotaLimit.String())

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
	f.failTask(t, first.ID, tierFailoverQuotaMsg(), taskfailure.ReasonAgentProviderQuotaLimit.String())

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
	if _, err := f.svc.FailTask(ctx, first.ID, tierFailoverQuotaMsg(), "", "", "",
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
	f.failTask(t, first.ID, tierFailoverQuotaMsg(), taskfailure.ReasonAgentProviderQuotaLimit.String())

	if queued := f.queuedTasks(t); len(queued) != 0 {
		t.Fatalf("no-eligible-member produced %d run(s), want none", len(queued))
	}
}

// TestTierFailover_GhostCompletionCoolsAndFailsOver is M-956: an empty
// "successful" run, failed by the backend guard, cools the tier and hands the
// turn to the next one.
func TestTierFailover_GhostCompletionCoolsAndFailsOver(t *testing.T) {
	f := newTierFailoverFixture(t)
	ctx := context.Background()

	first, err := f.svc.EnqueueTaskForIssue(ctx, f.issue)
	if err != nil {
		t.Fatalf("enqueue: %v", err)
	}
	f.runTask(t, first.ID)
	msg := "codebuddy returned " + taskfailure.GhostCompletionWitness + ", tool calls, or token usage"
	if _, _, err := f.svc.FailTaskWithReport(ctx, first.ID, protocol.TaskFailRequest{
		Error: msg, FailureReason: taskfailure.Classify(msg).String(), NoToolCallsStarted: true,
	}); err != nil {
		t.Fatalf("fail: %v", err)
	}

	queued := f.queuedTasks(t)
	if len(queued) != 1 {
		t.Fatalf("ghost completion produced %d run(s), want 1", len(queued))
	}
	if got := util.UUIDToString(queued[0].TierID); got != f.tierB {
		t.Fatalf("replacement on tier %s, want %s", got, f.tierB)
	}
	if !f.tierCooldownUntil(t, f.tierA).Valid {
		t.Fatal("ghost completion did not cool the failed tier")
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
	f.failTask(t, first.ID, tierFailoverQuotaMsg(), taskfailure.ReasonAgentProviderQuotaLimit.String())

	queued := f.queuedTasks(t)
	if len(queued) != 1 {
		t.Fatalf("first failover produced %d runs, want 1", len(queued))
	}
	second := queued[0]
	f.runTask(t, second.ID)
	f.failTask(t, second.ID, tierFailoverQuotaMsg(), taskfailure.ReasonAgentProviderQuotaLimit.String())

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

// asRole turns the fixture's agent into a flag-on Role whose tiers come from
// the role-keyed index. A Role has no runtime of its own, and it is the only
// kind of run a wakeup tier-stamps (M-681) — so it is the only kind where a
// wakeup-fired run is a failover candidate at all (M-695).
func (f *tierFailoverFixture) asRole(t *testing.T) {
	t.Helper()
	ctx := context.Background()
	agentID := util.MustParseUUID(f.agentID)
	// A Role is model-free (M-501): clear the runtime the fixture gave it.
	if _, err := f.pool.Exec(ctx, `UPDATE agent SET runtime_id = NULL WHERE id = $1`, agentID); err != nil {
		t.Fatalf("clear runtime: %v", err)
	}
	agent, err := f.q.UpdateAgent(ctx, db.UpdateAgentParams{
		ID:       agentID,
		Subtype:  pgtype.Text{String: "role", Valid: true},
		TierRole: pgtype.Text{String: "engineer", Valid: true},
		UseTiers: pgtype.Bool{Bool: false, Valid: true},
	})
	if err != nil {
		t.Fatalf("make role: %v", err)
	}
	f.agent = agent
	// A real Role is model-free and carries no agent_tier rows (M-499): its
	// tiers are the role-keyed index below. Clearing the fixture's rows keeps
	// the test on the same resolver production uses, so a failover that only
	// looks at agent_tier finds nothing here — as it would in production.
	if _, err := f.q.SetAgentTiers(ctx, agentID); err != nil {
		t.Fatalf("clear agent tiers: %v", err)
	}
	for idx, tierID := range []string{f.tierA, f.tierB} {
		if _, err := f.q.UpsertModelTierRole(ctx, db.UpsertModelTierRoleParams{
			WorkspaceID: util.MustParseUUID(f.workspaceID),
			TierID:      util.MustParseUUID(tierID),
			Role:        "engineer",
			Idx:         int32(idx),
		}); err != nil {
			t.Fatalf("role tier %s: %v", tierID, err)
		}
	}
	f.svc.FeatureFlags = roleFlagService(true, f.workspaceID)
}

// TestTierFailover_WakeupReplacementKeepsInstruction is the M-699 acceptance
// case: a run a `once` wakeup fired fails on quota, and the replacement the
// daemon claims still carries the instruction the wakeup was woken to do.
//
// The rule is turned off while that run is in flight, so the replacement must
// inherit the prompt payload (handoff note and wakeup_evidence) but not the
// wakeup identity: a row carrying wakeup_id is refused once the rule is
// disabled, and the work would be lost exactly when failover is needed.
func TestTierFailover_WakeupReplacementKeepsInstruction(t *testing.T) {
	f := newTierFailoverFixture(t)
	f.asRole(t)
	ctx := context.Background()
	wakeupSvc := &IssueWakeupService{Tasks: f.svc}

	const instruction = "Read the new M-699 review and post the verdict on the card."
	at := time.Now().Add(-time.Minute)
	w, err := wakeupSvc.Create(ctx,
		util.MustParseUUID(f.issueID), util.MustParseUUID(f.fx.UserID), pgtype.UUID{},
		WakeupInput{AgentID: f.agentID, Kind: "at", At: &at, Instruction: instruction})
	if err != nil {
		t.Fatalf("create wakeup: %v", err)
	}
	if err := wakeupSvc.dispatch(ctx, w); err != nil {
		t.Fatalf("dispatch wakeup: %v", err)
	}

	// The once rule is spent by its own fire: off, with the fired run as its
	// last task. A failover must not re-arm or re-fire it.
	w, err = f.q.GetIssueWakeup(ctx, db.GetIssueWakeupParams{ID: w.ID, WorkspaceID: w.WorkspaceID})
	if err != nil {
		t.Fatalf("reload wakeup: %v", err)
	}
	if w.Enabled {
		t.Fatal("precondition: a once wakeup must be spent after firing")
	}
	if !w.LastTaskID.Valid {
		t.Fatal("precondition: the fired wakeup has no run")
	}
	firedID := w.LastTaskID

	first, err := f.q.GetAgentTask(ctx, firedID)
	if err != nil {
		t.Fatalf("load fired run: %v", err)
	}
	if got := util.UUIDToString(first.TierID); got != f.tierA {
		t.Fatalf("precondition: wakeup run on tier %s, want idx-0 tier %s", got, f.tierA)
	}
	if !strings.Contains(first.HandoffNote.String, instruction) {
		t.Fatalf("precondition: wakeup run note = %q, want the instruction", first.HandoffNote.String)
	}

	// The rule is turned off while its run is in flight, the lifecycle end
	// state a replacement has to survive. Disable cancels unstarted wakeup
	// rows, so the run is marked running first, as a daemon would have it.
	f.runTask(t, first.ID)
	if _, err := wakeupSvc.Disable(ctx, util.MustParseUUID(f.issueID), w.ID, util.MustParseUUID(f.fx.UserID)); err != nil {
		t.Fatalf("disable wakeup: %v", err)
	}
	if err := wakeupSvc.CheckClaim(ctx, first); err == nil {
		t.Fatal("precondition: a disabled wakeup must no longer authorize its run")
	}

	f.failTask(t, first.ID, tierFailoverQuotaMsg(), taskfailure.ReasonAgentProviderQuotaLimit.String())

	queued := f.queuedTasks(t)
	if len(queued) != 1 {
		t.Fatalf("runnable runs after failover = %d, want exactly 1", len(queued))
	}
	replacement := queued[0]
	if got := util.UUIDToString(replacement.TierID); got != f.tierB {
		t.Fatalf("replacement tier = %s, want the next tier %s", got, f.tierB)
	}

	// The prompt context the daemon renders on claim still holds the wakeup
	// instruction, and the structured facts ride along.
	if got := replacement.HandoffNote.String; !strings.Contains(got, instruction) {
		t.Fatalf("replacement note = %q, want the wakeup instruction", got)
	}
	var inherited struct {
		WakeupID   string `json:"wakeup_id"`
		FailoverOf string `json:"failover_of_task_id"`
		Evidence   struct {
			Instruction string `json:"instruction"`
		} `json:"wakeup_evidence"`
	}
	if err := json.Unmarshal(replacement.Context, &inherited); err != nil {
		t.Fatalf("replacement context is not JSON: %v", err)
	}
	if inherited.WakeupID != "" {
		t.Fatalf("replacement copied wakeup identity %q; the disabled rule would make it unclaimable", inherited.WakeupID)
	}
	if inherited.FailoverOf != util.UUIDToString(first.ID) {
		t.Fatalf("replacement failover_of_task_id = %q, want %s", inherited.FailoverOf, util.UUIDToString(first.ID))
	}
	if inherited.Evidence.Instruction != instruction {
		t.Fatalf("replacement wakeup_evidence.instruction = %q, want %q", inherited.Evidence.Instruction, instruction)
	}

	// Claimable with the once rule already off — the whole point.
	if err := wakeupSvc.CheckClaim(ctx, replacement); err != nil {
		t.Fatalf("replacement claim authorization = %v, want nil", err)
	}

	// The failover neither re-fires nor re-arms the rule, and it is not
	// recorded as the wakeup's own run.
	after, err := f.q.GetIssueWakeup(ctx, db.GetIssueWakeupParams{ID: w.ID, WorkspaceID: w.WorkspaceID})
	if err != nil {
		t.Fatalf("reload wakeup after failover: %v", err)
	}
	if after.Enabled || !after.DisabledAt.Valid || after.LastTaskID != firedID {
		t.Fatalf("failover touched the wakeup: enabled=%v disabled_at=%v last_task=%s, want off on %s",
			after.Enabled, after.DisabledAt, util.UUIDToString(after.LastTaskID), util.UUIDToString(firedID))
	}
	if after.FireCount != w.FireCount {
		t.Fatalf("wakeup fire count = %d, want %d (no re-fire)", after.FireCount, w.FireCount)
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
		name       string
		task       db.AgentTaskQueue
		reason     string
		retried    bool
		idle       bool
		zeroOutput bool
		want       bool
	}{
		{name: "auto tier run on quota", task: tiered, reason: quota, want: true},
		{name: "auto tier run on capacity", task: tiered, reason: capacity, want: true},
		{
			name:   "wasted silent stop (idle watchdog, no tools, no output)",
			task:   tiered,
			reason: taskfailure.ReasonIdleWatchdog.String(),
			idle:   true,
			want:   true,
		},
		{
			// A watchdog stop after real output is a genuine hang, not a
			// provider refusal, so it keeps the flat path (M-887).
			name:   "idle watchdog after output",
			task:   tiered,
			reason: taskfailure.ReasonIdleWatchdog.String(),
			want:   false,
		},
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
			want:   true,
		},
		{
			name:       "zero-output chat turn",
			task:       withTier(tiered, func(q *db.AgentTaskQueue) { q.ChatSessionID = pgtype.UUID{Bytes: [16]byte{2}, Valid: true} }),
			reason:     quota,
			zeroOutput: true,
			want:       true,
		},
		{name: "a work failure is not a provider refusal", task: tiered, reason: taskfailure.ReasonTimeout.String(), want: false},
		{
			// A model the runtime catalog no longer offers is a member
			// property, not the work's (M-634/M-919).
			name:   "model not found in the runtime catalog",
			task:   tiered,
			reason: taskfailure.ReasonAgentModelNotFoundOrUnavailable.String(),
			want:   true,
		},
		{
			// Auth and upstream-server refusals before any output are tier
			// selection failures (M-919).
			name:       "zero-output provider auth refusal",
			task:       tiered,
			reason:     taskfailure.ReasonAgentProviderAuthOrAccess.String(),
			zeroOutput: true,
			want:       true,
		},
		{
			// The same reason after real work is about the task.
			name:   "provider auth refusal after output",
			task:   tiered,
			reason: taskfailure.ReasonAgentProviderAuthOrAccess.String(),
			want:   false,
		},
		{
			name:       "zero-output upstream 5xx",
			task:       tiered,
			reason:     taskfailure.ReasonAgentProviderServerError.String(),
			zeroOutput: true,
			want:       true,
		},
		{
			name:       "zero-output provider network",
			task:       tiered,
			reason:     taskfailure.ReasonAgentProviderNetwork.String(),
			zeroOutput: true,
			want:       true,
		},
		{
			name:   "provider network after output",
			task:   tiered,
			reason: taskfailure.ReasonAgentProviderNetwork.String(),
			want:   false,
		},
		{name: "auto-retry already made a child", task: tiered, reason: quota, retried: true, want: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := tierFailoverEligible(tc.task, tc.reason, tc.retried, tc.idle, tc.zeroOutput); got != tc.want {
				t.Fatalf("eligible = %v, want %v", got, tc.want)
			}
		})
	}
}

func withTier(task db.AgentTaskQueue, mutate func(*db.AgentTaskQueue)) db.AgentTaskQueue {
	mutate(&task)
	return task
}
