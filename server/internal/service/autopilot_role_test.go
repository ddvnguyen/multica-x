package service

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/multica-ai/multica/server/internal/testutil"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// M-947: run_only autopilots assigned to a Role (subtype='role',
// runtime_id=NULL) used to stamp agent.RuntimeID straight onto the task row,
// violating agent_task_queue_active_requires_runtime. Dispatch must resolve the
// Role's tier/runtime through the same TaskService path as issue enqueues, and
// park with tier_parked=true when no tier has capacity.

func autopilotRoleFixture(t *testing.T) (*tier423Setup, *AutopilotService) {
	t.Helper()
	s := tier423Fixture(t)
	s.svc.FeatureFlags = roleFlagService(true, s.wsID)
	svc := &AutopilotService{
		Queries:   s.qq,
		TxStarter: s.pool,
		Bus:       s.svc.Bus,
		TaskSvc:   s.svc,
	}
	return s, svc
}

func (s *tier423Setup) insertRunOnlyAutopilot(t *testing.T, assigneeID string) (string, string) {
	t.Helper()
	apID := s.fx.Insert(t, "autopilot", testutil.Cols{
		"workspace_id":    s.wsID,
		"title":           fmt.Sprintf("m947 run_only %d", time.Now().UnixNano()),
		"assignee_type":   "agent",
		"assignee_id":     assigneeID,
		"status":          "active",
		"execution_mode":  "run_only",
		"created_by_type": "member",
		"created_by_id":   s.fx.UserID,
	})
	trigID := s.fx.Insert(t, "autopilot_trigger", testutil.Cols{
		"autopilot_id":      apID,
		"kind":              "schedule",
		"enabled":           true,
		"cron_expression":   fmt.Sprintf("%d * * * *", time.Now().UnixNano()%60),
		"published_by_type": "member",
		"published_by_id":   s.fx.UserID,
		"created_by_type":   "member",
		"created_by_id":     s.fx.UserID,
	})
	return apID, trigID
}

func (s *tier423Setup) dispatchRunOnlyAutopilot(t *testing.T, svc *AutopilotService, apID, trigID string) *db.AutopilotRun {
	t.Helper()
	ctx := context.Background()
	ap, err := s.qq.GetAutopilot(ctx, util.MustParseUUID(apID))
	if err != nil {
		t.Fatalf("load autopilot: %v", err)
	}
	run, err := svc.DispatchAutopilot(ctx, ap, util.MustParseUUID(trigID), "schedule", nil)
	if err != nil {
		t.Fatalf("DispatchAutopilot: %v", err)
	}
	if run == nil {
		t.Fatal("dispatch returned no run")
	}
	return run
}

func TestAutopilotRunOnlyRoleResolvesTierAndRuntime(t *testing.T) {
	s, svc := autopilotRoleFixture(t)
	ctx := context.Background()
	rt := s.runtime(t, "m947 role rt")
	tier := s.tier(t, "m947-role-tier", 0, rt, []string{"engineer"}, false, i32(60))
	role := roleForPilot(t, s, "m947 role", "engineer")

	apID, trigID := s.insertRunOnlyAutopilot(t, util.UUIDToString(role.ID))
	run := s.dispatchRunOnlyAutopilot(t, svc, apID, trigID)
	if run.Status != "running" {
		t.Fatalf("run status = %q, want running (failure=%q)", run.Status, run.FailureReason.String)
	}

	task, err := s.qq.GetAutopilotTaskByRun(ctx, run.ID)
	if err != nil {
		t.Fatalf("load run_only task: %v", err)
	}
	if util.UUIDToString(task.RuntimeID) != util.UUIDToString(rt) {
		t.Fatalf("task runtime = %q, want tier runtime %q", util.UUIDToString(task.RuntimeID), util.UUIDToString(rt))
	}
	if util.UUIDToString(task.TierID) != util.UUIDToString(tier.ID) {
		t.Fatalf("task tier = %q, want %q", util.UUIDToString(task.TierID), util.UUIDToString(tier.ID))
	}
	if task.TierParked {
		t.Fatal("task parked despite free tier capacity")
	}
	if task.ModelOverride.String != tier.Model {
		t.Fatalf("task model_override = %q, want %q", task.ModelOverride.String, tier.Model)
	}
}

func TestAutopilotRunOnlyRoleParksWhenFullAndRestamps(t *testing.T) {
	s, svc := autopilotRoleFixture(t)
	ctx := context.Background()
	rt := s.runtime(t, "m947 parked rt")
	tier := s.tier(t, "m947-parked-tier", 0, rt, []string{"engineer"}, false, i32(60))
	role := roleForPilot(t, s, "m947 parked role", "engineer")

	future := pgtype.Timestamptz{Time: time.Now().Add(time.Hour), Valid: true}
	if err := s.qq.SetModelTierCooldown(ctx, db.SetModelTierCooldownParams{ID: tier.ID, CooldownUntil: future}); err != nil {
		t.Fatalf("cool tier: %v", err)
	}

	apID, trigID := s.insertRunOnlyAutopilot(t, util.UUIDToString(role.ID))
	run := s.dispatchRunOnlyAutopilot(t, svc, apID, trigID)
	if run.Status != "running" {
		t.Fatalf("run status = %q, want running (failure=%q)", run.Status, run.FailureReason.String)
	}

	parked, err := s.qq.GetAutopilotTaskByRun(ctx, run.ID)
	if err != nil {
		t.Fatalf("load parked task: %v", err)
	}
	if parked.RuntimeID.Valid || !parked.TierParked {
		t.Fatalf("full-tier Role task not parked: runtime=%v tier_parked=%v", parked.RuntimeID.Valid, parked.TierParked)
	}

	if err := s.qq.SetModelTierCooldown(ctx, db.SetModelTierCooldownParams{ID: tier.ID, CooldownUntil: pgtype.Timestamptz{}}); err != nil {
		t.Fatalf("clear cooldown: %v", err)
	}
	stamped := s.svc.RestampRuntimelessTierTasks(ctx)
	var restamped *db.AgentTaskQueue
	for i := range stamped {
		if util.UUIDToString(stamped[i].ID) == util.UUIDToString(parked.ID) {
			restamped = &stamped[i]
			break
		}
	}
	if restamped == nil {
		t.Fatal("restamp sweep did not pick up the parked run_only Role task")
	}
	if util.UUIDToString(restamped.RuntimeID) != util.UUIDToString(rt) {
		t.Fatalf("restamped runtime = %q, want %q", util.UUIDToString(restamped.RuntimeID), util.UUIDToString(rt))
	}
	if util.UUIDToString(restamped.TierID) != util.UUIDToString(tier.ID) {
		t.Fatalf("restamped tier = %q, want %q", util.UUIDToString(restamped.TierID), util.UUIDToString(tier.ID))
	}
	if restamped.TierParked {
		t.Fatal("restamped task still marked tier_parked")
	}
}
