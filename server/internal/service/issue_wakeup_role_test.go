package service

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/multica-ai/multica/server/internal/testutil"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// every `a.RuntimeID.Valid` gate in the wakeup service, so `multica issue
// wakeup create` as/for a Role failed with 403 and system wakeups skipped
// Roles. These tests pin the fix: create/fire/claim through the Role's tier,
// parked-when-full with restamp, system-rule delivery, and fail-closed gates.

// roleWakeSetup is tier423Fixture (tier + Role helpers) with the Role flag on,
// seeded statuses for the wakeup active gates, and a wakeup service over the
// same TaskService.
func roleWakeSetup(t *testing.T) (*tier423Setup, *IssueWakeupService) {
	t.Helper()
	s := tier423Fixture(t)
	s.svc.FeatureFlags = roleFlagService(true, s.wsID)
	if err := s.qq.SeedIssueStatusEntries(context.Background(), util.MustParseUUID(s.wsID)); err != nil {
		t.Fatalf("seed statuses: %v", err)
	}
	return s, &IssueWakeupService{Tasks: s.svc}
}

func roleWakeRole(t *testing.T, s *tier423Setup, ws *IssueWakeupService, name string) (db.ModelTier, db.Agent) {
	t.Helper()
	rt := s.runtime(t, name+" rt")
	tier := s.tier(t, name+"-tier", 0, rt, []string{"engineer"}, false, i32(60))
	role := roleForPilotNoTiers(t, s, name+" role", "engineer")
	_ = ws
	return tier, role
}

func roleWakeTask(t *testing.T, s *tier423Setup, wakeupID pgtype.UUID) db.AgentTaskQueue {
	t.Helper()
	// FindPendingWakeupTask reads context->>'wakeup_id', so the fired row is
	// found even though the create path never returns it.
	task, err := s.qq.FindPendingWakeupTask(context.Background(), util.UUIDToString(wakeupID))
	if err != nil {
		t.Fatalf("load wakeup task: %v", err)
	}
	return task
}

// Creating and firing a wakeup targeting a flag-on Role stamps the Role's
// tier/runtime/model (like an ordinary enqueue) and passes CheckClaim.
func TestIssueWakeupRoleFireStampsTierAndClaimable(t *testing.T) {
	s, ws := roleWakeSetup(t)
	ctx := context.Background()
	tier, role := roleWakeRole(t, s, ws, "m681 fire")
	issueID := util.MustParseUUID(s.fx.Issue(t, "m681 fire issue", testutil.Cols{}))
	member := util.MustParseUUID(s.fx.UserID)

	w, err := ws.Create(ctx, issueID, member, pgtype.UUID{}, WakeupInput{
		AgentID: util.UUIDToString(role.ID), Kind: "event", Mode: "continuous",
		EventTypes: []string{"comment.created"}, Instruction: "Watch comments",
	})
	if err != nil {
		t.Fatalf("create wakeup for a flag-on Role: %v", err)
	}
	s.fx.Comment(t, util.UUIDToString(issueID), "hello")
	if err := ws.dispatch(ctx, w); err != nil {
		t.Fatalf("dispatch Role wakeup: %v", err)
	}
	task := roleWakeTask(t, s, w.ID)
	if util.UUIDToString(task.TierID) != util.UUIDToString(tier.ID) {
		t.Fatalf("task tier = %s, want %s", util.UUIDToString(task.TierID), util.UUIDToString(tier.ID))
	}
	if !task.RuntimeID.Valid {
		t.Fatal("Role wakeup task carries no runtime")
	}
	if task.TierParked {
		t.Fatal("Role wakeup task parked despite free capacity")
	}
	if task.ModelOverride.String == "" {
		t.Fatal("Role wakeup task carries no model override")
	}
	if err := ws.CheckClaim(ctx, task); err != nil {
		t.Fatalf("CheckClaim on Role wakeup task: %v", err)
	}
	claimed, err := s.qq.ClaimAgentTask(ctx, db.ClaimAgentTaskParams{
		AgentID: role.ID, RuntimeID: task.RuntimeID,
		PrepareLeaseSecs: 60, RuntimeStaleSecs: RuntimeClaimFreshnessSeconds,
	})
	if err != nil {
		t.Fatalf("claim tier-stamped Role wakeup task: %v", err)
	}
	if util.UUIDToString(claimed.ID) != util.UUIDToString(task.ID) {
		t.Fatalf("claimed %s, want %s", util.UUIDToString(claimed.ID), util.UUIDToString(task.ID))
	}
}

// A Role wakeup fired while every tier is cooling parks runtime-less (no
// failure, receipts consumed) and the restamp sweep stamps it when capacity
// frees.
func TestIssueWakeupRoleParksWhenFullAndRestamps(t *testing.T) {
	s, ws := roleWakeSetup(t)
	ctx := context.Background()
	tier, role := roleWakeRole(t, s, ws, "m681 park")
	issueID := util.MustParseUUID(s.fx.Issue(t, "m681 park issue", testutil.Cols{}))
	member := util.MustParseUUID(s.fx.UserID)

	w, err := ws.Create(ctx, issueID, member, pgtype.UUID{}, WakeupInput{
		AgentID: util.UUIDToString(role.ID), Kind: "event", Mode: "continuous",
		EventTypes: []string{"comment.created"}, Instruction: "Watch comments",
	})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	future := pgtype.Timestamptz{Time: time.Now().Add(time.Hour), Valid: true}
	if err := s.qq.SetModelTierCooldown(ctx, db.SetModelTierCooldownParams{ID: tier.ID, CooldownUntil: future}); err != nil {
		t.Fatalf("cool tier: %v", err)
	}
	s.fx.Comment(t, util.UUIDToString(issueID), "hello")
	if err := ws.dispatch(ctx, w); err != nil {
		t.Fatalf("dispatch while full: %v", err)
	}
	parked := roleWakeTask(t, s, w.ID)
	if parked.RuntimeID.Valid || !parked.TierParked {
		t.Fatalf("full-tier Role wakeup not parked: runtime=%v parked=%v", parked.RuntimeID.Valid, parked.TierParked)
	}
	if err := s.qq.SetModelTierCooldown(ctx, db.SetModelTierCooldownParams{ID: tier.ID, CooldownUntil: pgtype.Timestamptz{}}); err != nil {
		t.Fatalf("clear cooldown: %v", err)
	}
	stamped := s.svc.RestampRuntimelessTierTasks(ctx)
	found := false
	for _, row := range stamped {
		if util.UUIDToString(row.ID) == util.UUIDToString(parked.ID) {
			found = true
			parked = row
		}
	}
	if !found {
		t.Fatal("restamp sweep did not pick up the parked Role wakeup row")
	}
	if util.UUIDToString(parked.TierID) != util.UUIDToString(tier.ID) {
		t.Fatalf("restamped tier = %s, want %s", util.UUIDToString(parked.TierID), util.UUIDToString(tier.ID))
	}
	if err := ws.CheckClaim(ctx, parked); err != nil {
		t.Fatalf("CheckClaim after restamp: %v", err)
	}
}

// The child_done system rule reaches a Role assignee and stamps its tier.
func TestIssueWakeupSystemRuleWakesRoleAssignee(t *testing.T) {
	s, ws := roleWakeSetup(t)
	ctx := context.Background()
	tier, role := roleWakeRole(t, s, ws, "m681 sys")
	parentID := util.MustParseUUID(s.fx.Issue(t, "m681 sys parent", testutil.Cols{
		"assignee_type": "agent",
		"assignee_id":   util.UUIDToString(role.ID),
		"status":        "in_progress",
	}))
	child1 := s.fx.Issue(t, "m681 sys child 1", testutil.Cols{"parent_issue_id": util.UUIDToString(parentID), "stage": 1, "status": "in_progress"})
	s.fx.Issue(t, "m681 sys child 2", testutil.Cols{"parent_issue_id": util.UUIDToString(parentID), "stage": 2, "status": "backlog"})
	if err := ws.ProcessChildEvents(ctx, parentID); err != nil {
		t.Fatalf("process attach events: %v", err)
	}
	// Stage 1 fully closes while stage 2 waits: the system rule's reading.
	s.fx.Exec(t, "UPDATE issue SET status='done' WHERE id=$1", child1)
	if err := ws.ProcessChildEvents(ctx, parentID); err != nil {
		t.Fatalf("process close events: %v", err)
	}
	var task db.AgentTaskQueue
	tasks, err := s.qq.ListTasksByIssue(context.Background(), parentID)
	if err != nil {
		t.Fatalf("list parent tasks: %v", err)
	}
	for _, row := range tasks {
		if len(row.Context) == 0 {
			continue
		}
		var parsed map[string]any
		if jerr := json.Unmarshal(row.Context, &parsed); jerr != nil {
			continue
		}
		if _, ok := parsed["wakeup_system"]; ok {
			task = row
		}
	}
	if !task.ID.Valid {
		t.Fatal("system rule started no run for the Role assignee")
	}
	if util.UUIDToString(task.AgentID) != util.UUIDToString(role.ID) {
		t.Fatalf("system run agent = %s, want Role %s", util.UUIDToString(task.AgentID), util.UUIDToString(role.ID))
	}
	if util.UUIDToString(task.TierID) != util.UUIDToString(tier.ID) {
		t.Fatalf("system run tier = %s, want %s", util.UUIDToString(task.TierID), util.UUIDToString(tier.ID))
	}
	if !task.RuntimeID.Valid {
		t.Fatal("system Role run carries no runtime")
	}
	if err := ws.CheckClaim(ctx, task); err != nil {
		t.Fatalf("CheckClaim on system Role run: %v", err)
	}
}

// Fail-closed: flag-off Roles and runtime-less plain Agents cannot create
// wakeups, and a Role whose flag goes off before the fire disables the rule
// instead of running.
func TestIssueWakeupRoleFailClosed(t *testing.T) {
	s, ws := roleWakeSetup(t)
	ctx := context.Background()
	_, role := roleWakeRole(t, s, ws, "m681 closed")
	plainID := util.MustParseUUID(s.fx.Agent(t, "m681 plain", "", testutil.Cols{"owner_id": s.fx.UserID}))
	issueID := util.MustParseUUID(s.fx.Issue(t, "m681 closed issue", testutil.Cols{}))
	member := util.MustParseUUID(s.fx.UserID)
	in := func(agentID string) WakeupInput {
		return WakeupInput{AgentID: agentID, Kind: "event", Mode: "continuous",
			EventTypes: []string{"comment.created"}, Instruction: "Watch"}
	}

	s.svc.FeatureFlags = roleFlagService(false, s.wsID)
	if _, err := ws.Create(ctx, issueID, member, pgtype.UUID{}, in(util.UUIDToString(role.ID))); err == nil {
		t.Fatal("flag-off Role wakeup create must fail closed")
	}
	s.svc.FeatureFlags = roleFlagService(true, s.wsID)
	if _, err := ws.Create(ctx, issueID, member, pgtype.UUID{}, in(util.UUIDToString(plainID))); err == nil {
		t.Fatal("runtime-less plain Agent wakeup create must fail closed")
	}

	w, err := ws.Create(ctx, issueID, member, pgtype.UUID{}, in(util.UUIDToString(role.ID)))
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	s.svc.FeatureFlags = roleFlagService(false, s.wsID)
	s.fx.Comment(t, util.UUIDToString(issueID), "hello")
	if err := ws.dispatch(ctx, w); err != nil {
		t.Fatalf("dispatch with flag off: %v", err)
	}
	got, err := s.qq.LocklessWakeup(ctx, w.ID)
	if err != nil {
		t.Fatalf("load rule: %v", err)
	}
	if got.Enabled {
		t.Fatal("rule stayed enabled after firing with the Role flag off")
	}
	if n := s.fx.Count(t, "SELECT count(*) FROM agent_task_queue WHERE context->>'wakeup_id'=$1", util.UUIDToString(w.ID)); n != 0 {
		t.Fatalf("flag-off fire queued %d runs", n)
	}
	if err := ws.CheckClaim(ctx, db.AgentTaskQueue{AgentID: role.ID, IssueID: issueID, OriginatorUserID: member,
		Context: []byte(`{"wakeup_id":"` + util.UUIDToString(w.ID) + `","wakeup_revision":1}`)}); err == nil {
		t.Fatal("CheckClaim for a flag-off Role must fail closed")
	}
}
