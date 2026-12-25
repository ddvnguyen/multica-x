package service

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/multica-ai/multica/server/internal/events"
	obsmetrics "github.com/multica-ai/multica/server/internal/metrics"
	"github.com/multica-ai/multica/server/internal/testutil"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

type machineLimitTestFixture struct {
	svc        *TaskService
	q          *db.Queries
	pool       *pgxpool.Pool
	fx         *testutil.Fixture
	ownerID    string
	wsA        string
	wsB        string
	daemonID   string
	provider   string
	runtimeKey string
	rtA        pgtype.UUID
	rtB        pgtype.UUID
	agentA     pgtype.UUID
	agentB     pgtype.UUID
	taskA      string
	taskB      string
}

func newMachineLimitTestFixture(t *testing.T) *machineLimitTestFixture {
	t.Helper()
	pool := sharedTestPool(t)
	bootstrap := testutil.New(pool, "", "")
	suffix := time.Now().UnixNano()
	ownerID := bootstrap.User(t,
		fmt.Sprintf("machine-limit-owner-%d", suffix),
		fmt.Sprintf("machine-limit-owner-%d@example.test", suffix),
	)
	wsA := bootstrap.Workspace(t,
		fmt.Sprintf("machine-limit-a-%d", suffix),
		fmt.Sprintf("machine-limit-a-%d", suffix),
	)
	wsB := bootstrap.Workspace(t,
		fmt.Sprintf("machine-limit-b-%d", suffix),
		fmt.Sprintf("machine-limit-b-%d", suffix),
	)
	fx := testutil.New(pool, wsA, ownerID)
	fx.Member(t, wsA, ownerID, "owner")
	fx.Member(t, wsB, ownerID, "owner")
	daemonID := fmt.Sprintf("machine-limit-daemon-%d", suffix)
	provider := "machine_limit_model_provider"
	insertRuntime := func(wsID string) string {
		return fx.Runtime(t, "machine-limit-runtime", testutil.Cols{
			"workspace_id": wsID,
			"daemon_id":    daemonID,
			"runtime_mode": "local",
			"provider":     provider,
			"owner_id":     ownerID,
			"visibility":   "private",
		})
	}
	rtAStr := insertRuntime(wsA)
	rtBStr := insertRuntime(wsB)
	insertAgentAndTask := func(wsID, runtimeID, label string) (pgtype.UUID, string) {
		agentID := fx.Agent(t, "machine-limit-agent-"+label, runtimeID, testutil.Cols{
			"workspace_id":         wsID,
			"runtime_mode":         "local",
			"owner_id":             ownerID,
			"max_concurrent_tasks": 5,
		})
		issueID := fx.Issue(t, "machine-limit-issue-"+label, testutil.Cols{"workspace_id": wsID})
		taskID := fx.Task(t, agentID, testutil.Cols{
			"runtime_id": runtimeID,
			"issue_id":   issueID,
			"status":     "queued",
		})
		return util.MustParseUUID(agentID), taskID
	}
	agentA, taskA := insertAgentAndTask(wsA, rtAStr, "a")
	agentB, taskB := insertAgentAndTask(wsB, rtBStr, "b")
	q := db.New(pool)
	m := obsmetrics.NewBusinessMetrics()
	svc := NewTaskService(q, pool, nil, events.New())
	svc.Metrics = m
	f := &machineLimitTestFixture{
		svc:        svc,
		q:          q,
		pool:       pool,
		fx:         fx,
		ownerID:    ownerID,
		wsA:        wsA,
		wsB:        wsB,
		daemonID:   daemonID,
		provider:   provider,
		runtimeKey: "provider:" + provider,
		rtA:        util.MustParseUUID(rtAStr),
		rtB:        util.MustParseUUID(rtBStr),
		agentA:     agentA,
		agentB:     agentB,
		taskA:      taskA,
		taskB:      taskB,
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(),
			`DELETE FROM machine_runtime_limit WHERE owner_id = $1 AND daemon_id = $2 AND runtime_key = $3`,
			ownerID, daemonID, f.runtimeKey)
	})
	return f
}

func (f *machineLimitTestFixture) setMachineLimit(t *testing.T, limit int32) {
	t.Helper()
	if err := f.q.UpsertMMXMachineRuntimeLimit(context.Background(), db.UpsertMMXMachineRuntimeLimitParams{
		OwnerID:       f.ownerID,
		DaemonID:      f.daemonID,
		RuntimeKey:    f.runtimeKey,
		MaxConcurrent: limit,
	}); err != nil {
		t.Fatalf("set machine limit: %v", err)
	}
}

func (f *machineLimitTestFixture) taskStatus(t *testing.T, taskID string) string {
	t.Helper()
	var status string
	if err := f.pool.QueryRow(context.Background(),
		`SELECT status FROM agent_task_queue WHERE id = $1`, taskID).Scan(&status); err != nil {
		t.Fatalf("read task status: %v", err)
	}
	return status
}

func (f *machineLimitTestFixture) createTierAndMember(t *testing.T, wsID string, runtimeID pgtype.UUID, name, model string) (db.ModelTier, db.ModelTierMember) {
	t.Helper()
	ctx := context.Background()
	tier, err := f.q.CreateModelTier(ctx, db.CreateModelTierParams{
		WorkspaceID:   util.MustParseUUID(wsID),
		Name:          name,
		Idx:           0,
		RuntimeID:     runtimeID,
		Provider:      "claude",
		Model:         model,
		ProviderSlots: 1,
		Enabled:       true,
	})
	if err != nil {
		t.Fatalf("create tier %s: %v", name, err)
	}
	t.Cleanup(func() {
		_, _ = f.pool.Exec(context.Background(), `DELETE FROM model_tier_member WHERE tier_id = $1`, tier.ID)
		_, _ = f.pool.Exec(context.Background(), `DELETE FROM model_tier WHERE id = $1`, tier.ID)
	})
	member := seedTierMember(t, f.q, util.UUIDToString(tier.ID), util.UUIDToString(runtimeID), "claude", model, 0, 1)
	return tier, member
}

// TestMachineRuntimeLimit_CapSharedAcrossWorkspaces proves the machine-wide cap
// gates claims across two workspaces on one owner + machine + runtime key even
// though each runtime's own cap and each agent's cap still have room.
func TestMachineRuntimeLimit_CapSharedAcrossWorkspaces(t *testing.T) {
	f := newMachineLimitTestFixture(t)
	ctx := context.Background()
	f.setMachineLimit(t, 1)

	first, err := f.svc.ClaimTask(ctx, f.agentA)
	if err != nil {
		t.Fatalf("claim workspace A: %v", err)
	}
	if first == nil {
		t.Fatal("workspace A claim returned nil, want its queued task")
	}
	if got := f.taskStatus(t, f.taskA); got != "dispatched" {
		t.Fatalf("task A status = %s, want dispatched", got)
	}

	second, err := f.svc.ClaimTask(ctx, f.agentB)
	if err != nil {
		t.Fatalf("claim workspace B under machine cap: %v", err)
	}
	if second != nil {
		t.Fatalf("workspace B claimed %s while workspace A's task filled the machine cap", util.UUIDToString(second.ID))
	}
	if got := f.taskStatus(t, f.taskB); got != "queued" {
		t.Fatalf("task B status = %s, want queued while machine cap is full", got)
	}

	// Finishing the first task frees the machine slot for workspace B.
	if _, err := f.pool.Exec(ctx,
		`UPDATE agent_task_queue SET status = 'completed', completed_at = now() WHERE id = $1`,
		util.MustParseUUID(f.taskA)); err != nil {
		t.Fatalf("complete task A: %v", err)
	}
	third, err := f.svc.ClaimTask(ctx, f.agentB)
	if err != nil {
		t.Fatalf("claim workspace B after slot freed: %v", err)
	}
	if third == nil {
		t.Fatal("workspace B claim returned nil after the machine slot was freed")
	}
}

// TestMachineRuntimeLimit_CooldownPropagatesAndOverlays proves a quota cooldown
// armed in workspace A is copied to workspace B's member row and, even when a
// sibling row is written directly without propagation, the resolver overlay
// still sees the machine-wide cooldown (members and legacy tiers).
func TestMachineRuntimeLimit_CooldownPropagatesAndOverlays(t *testing.T) {
	f := newMachineLimitTestFixture(t)
	ctx := context.Background()
	_, memberA := f.createTierAndMember(t, f.wsA, f.rtA, "ml-a", "model-shared")
	tierB, memberB := f.createTierAndMember(t, f.wsB, f.rtB, "ml-b", "model-shared")

	until := pgtype.Timestamptz{Time: time.Now().Add(30 * time.Minute), Valid: true}
	if err := f.q.SetModelTierMemberCooldown(ctx, db.SetModelTierMemberCooldownParams{
		ID:            memberA.ID,
		CooldownUntil: until,
	}); err != nil {
		t.Fatalf("cool workspace A member: %v", err)
	}
	// A cooldown armed in workspace A must make workspace B's tier unavailable
	// even before any propagation write reaches B's member row.
	if got := f.svc.tierUnavailableReason(ctx, tierB, time.Now()); !strings.Contains(got, "cooling until") {
		t.Fatalf("workspace B tier unavailable reason = %q, want machine cooldown to block it", got)
	}

	// Direct pooled write (no application propagation): the overlay must still
	// see workspace A's cooldown for workspace B's member, without persisting
	// the overlay value to workspace B's row.
	overlayMembers := []db.ModelTierMember{memberB}
	f.svc.applyMachineCooldownsMMX(ctx, []db.ModelTier{tierB}, map[string][]db.ModelTierMember{
		util.UUIDToString(tierB.ID): overlayMembers,
	})
	gotOverlay := overlayMembers[0].CooldownUntil
	if !gotOverlay.Valid || gotOverlay.Time.Before(time.Now().Add(25*time.Minute)) {
		t.Fatalf("overlay member cooldown = %v, want ~30m from workspace A's cooldown", gotOverlay)
	}
	refetched, err := f.q.GetModelTierMember(ctx, memberB.ID)
	if err != nil {
		t.Fatalf("reload member B: %v", err)
	}
	if refetched.CooldownUntil.Valid {
		t.Fatalf("overlay unexpectedly persisted cooldown %v to workspace B member", refetched.CooldownUntil)
	}

	// Application propagation copies the deadline to workspace B's row.
	if err := f.svc.propagateMachineCooldownFromTaskMMX(ctx, f.q, db.AgentTaskQueue{TierMemberID: memberA.ID}); err != nil {
		t.Fatalf("propagate machine cooldown: %v", err)
	}
	propagated, err := f.q.GetModelTierMember(ctx, memberB.ID)
	if err != nil {
		t.Fatalf("reload propagated member B: %v", err)
	}
	if !propagated.CooldownUntil.Valid || propagated.CooldownUntil.Time.Before(time.Now().Add(25*time.Minute)) {
		t.Fatalf("propagated member B cooldown = %v, want ~30m", propagated.CooldownUntil)
	}
	if got := f.svc.tierUnavailableReason(ctx, tierB, time.Now()); !strings.Contains(got, "cooling until") {
		t.Fatalf("workspace B tier unavailable reason after propagation = %q, want cooling", got)
	}

	// Legacy tier rows (no members) use the tier.cooldown_until union branch.
	legacyA, err := f.q.CreateModelTier(ctx, db.CreateModelTierParams{
		WorkspaceID: util.MustParseUUID(f.wsA), Name: "ml-legacy-a", Idx: 1,
		RuntimeID: f.rtA, Provider: "claude", Model: "legacy-model", ProviderSlots: 1, Enabled: true,
	})
	if err != nil {
		t.Fatalf("create legacy tier A: %v", err)
	}
	legacyB, err := f.q.CreateModelTier(ctx, db.CreateModelTierParams{
		WorkspaceID: util.MustParseUUID(f.wsB), Name: "ml-legacy-b", Idx: 1,
		RuntimeID: f.rtB, Provider: "claude", Model: "legacy-model", ProviderSlots: 1, Enabled: true,
	})
	if err != nil {
		t.Fatalf("create legacy tier B: %v", err)
	}
	t.Cleanup(func() {
		_, _ = f.pool.Exec(context.Background(), `DELETE FROM model_tier_member WHERE tier_id IN ($1, $2)`, legacyA.ID, legacyB.ID)
		_, _ = f.pool.Exec(context.Background(), `DELETE FROM model_tier WHERE id IN ($1, $2)`, legacyA.ID, legacyB.ID)
	})
	if err := f.q.SetModelTierCooldown(ctx, db.SetModelTierCooldownParams{
		ID:            legacyA.ID,
		CooldownUntil: until,
	}); err != nil {
		t.Fatalf("cool legacy tier A: %v", err)
	}
	legacyTiers := []db.ModelTier{legacyB}
	f.svc.applyMachineCooldownsMMX(ctx, legacyTiers, map[string][]db.ModelTierMember{})
	if !legacyTiers[0].CooldownUntil.Valid || legacyTiers[0].CooldownUntil.Time.Before(time.Now().Add(25*time.Minute)) {
		t.Fatalf("legacy tier B overlay cooldown = %v, want ~30m from legacy tier A", legacyTiers[0].CooldownUntil)
	}
}

// TestMachineRuntimeLimit_ConcurrentClaimsNeverExceedCap races two workspaces
// claiming at once against a real database with machine limit 1: the
// advisory-lock serialized count+claim must let exactly one workspace dispatch
// and leave the sibling's task queued. Repeated rounds widen the race window.
func TestMachineRuntimeLimit_ConcurrentClaimsNeverExceedCap(t *testing.T) {
	ctx := context.Background()
	for round := 0; round < 5; round++ {
		round := round
		t.Run(fmt.Sprintf("round-%d", round), func(t *testing.T) {
			f := newMachineLimitTestFixture(t)
			f.setMachineLimit(t, 1)

			start := make(chan struct{})
			type claimResult struct {
				task *db.AgentTaskQueue
				err  error
			}
			results := make(chan claimResult, 2)
			claim := func(agent pgtype.UUID) {
				<-start
				task, err := f.svc.ClaimTask(ctx, agent)
				results <- claimResult{task: task, err: err}
			}
			go claim(f.agentA)
			go claim(f.agentB)
			close(start)

			claimed := 0
			for i := 0; i < 2; i++ {
				res := <-results
				if res.err != nil {
					t.Fatalf("concurrent claim error: %v", res.err)
				}
				if res.task != nil {
					claimed++
				}
			}
			if claimed != 1 {
				t.Fatalf("concurrent claims dispatched %d tasks, want exactly 1 under machine limit 1", claimed)
			}
			statuses := map[string]int{}
			for _, id := range []string{f.taskA, f.taskB} {
				statuses[f.taskStatus(t, id)]++
			}
			if statuses["dispatched"] != 1 || statuses["queued"] != 1 {
				t.Fatalf("task statuses after concurrent claims = %v, want one dispatched and one queued", statuses)
			}
		})
	}
}
