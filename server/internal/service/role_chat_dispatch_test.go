package service

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/dbid"
)

// M-1284: chat with an Agent-Role failed because the wakeup dispatch path
// required a bound runtime_id and skipped the tier resolver. A runtime-less
// Role must still be refused when the workspace flag is off, and when the flag
// is on it must enqueue a task stamped with its resolved tier, runtime and
// model — exactly like the plain chat send path.
func TestChatWakeupDispatchRoleGuardAndTierStamp(t *testing.T) {
	s := tier423Fixture(t)
	ctx := context.Background()
	rt := s.runtime(t, "m1284 chat rt")
	tier := s.tier(t, "m1284-chat-tier", 0, rt, []string{"engineer"}, false, i32(60))
	role := roleForPilotNoTiers(t, s, "m1284 chat role", "engineer")
	sessionID := util.MustParseUUID(s.fx.ChatSession(t, util.UUIDToString(role.ID)))
	requester := util.MustParseUUID(s.fx.UserID)
	workspaceID := util.MustParseUUID(s.wsID)

	wakeup, err := s.qq.CreateChatWakeup(ctx, db.CreateChatWakeupParams{
		ID:            dbid.NewV7(),
		WorkspaceID:   workspaceID,
		ChatSessionID: sessionID,
		AgentID:       role.ID,
		RequesterID:   requester,
		Title:         "m1284",
		Instruction:   "report",
		Kind:          "at",
		FireAt:        pgtype.Timestamptz{Time: time.Now().Add(time.Hour), Valid: true},
		NextEvalAt:    pgtype.Timestamptz{Time: time.Now().Add(time.Hour), Valid: true},
		ExpiresAt:     pgtype.Timestamptz{Time: time.Now().Add(24 * time.Hour), Valid: true},
	})
	if err != nil {
		t.Fatalf("create wakeup: %v", err)
	}

	enqueue := func() (db.AgentTaskQueue, error) {
		tx, err := s.pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin: %v", err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		return s.svc.enqueueChatWakeupTaskTx(ctx, s.qq.WithTx(tx), wakeup, "wake up", PreparedChatTaskEnqueue{accountableUser: requester})
	}

	// Flag off: a runtime-less Role stays fail-closed.
	s.svc.FeatureFlags = roleFlagService(false, s.wsID)
	if _, err := enqueue(); !errors.Is(err, ErrChatTaskAgentNoRuntime) {
		t.Fatalf("flag-off Role dispatch err = %v, want ErrChatTaskAgentNoRuntime", err)
	}
	if _, err := s.svc.PrepareChatTaskEnqueue(ctx, role.ID, requester); !errors.Is(err, ErrChatTaskAgentNoRuntime) {
		t.Fatalf("flag-off Role prepare err = %v, want ErrChatTaskAgentNoRuntime", err)
	}

	// Flag on: the tier resolver supplies runtime + model and the task carries
	// the stamp so the running header/panel can show the tier badge.
	s.svc.FeatureFlags = roleFlagService(true, s.wsID)
	task, err := enqueue()
	if err != nil {
		t.Fatalf("flag-on Role dispatch: %v", err)
	}
	if task.TierID != tier.ID {
		t.Errorf("tier_id = %s, want %s", util.UUIDToString(task.TierID), util.UUIDToString(tier.ID))
	}
	if task.RuntimeID != rt {
		t.Errorf("runtime_id = %s, want %s", util.UUIDToString(task.RuntimeID), util.UUIDToString(rt))
	}
	if !task.ModelOverride.Valid || task.ModelOverride.String != "m-"+tier.Name {
		t.Errorf("model_override = %+v, want %q", task.ModelOverride, "m-"+tier.Name)
	}
}

// M-1284: the app-decision resume path had the same missing Role exemption.
// A runtime-less Role must be refused flag-off and enqueue a tier-stamped run
// flag-on.
func TestAppDecisionRoleGuardAndTierStamp(t *testing.T) {
	s := tier423Fixture(t)
	ctx := context.Background()
	rt := s.runtime(t, "m1284 decision rt")
	tier := s.tier(t, "m1284-decision-tier", 0, rt, []string{"engineer"}, false, i32(60))
	role := roleForPilotNoTiers(t, s, "m1284 decision role", "engineer")
	issueID := util.MustParseUUID(s.fx.Issue(t, "m1284 decision issue"))
	actor := util.MustParseUUID(s.fx.UserID)
	requestID := dbid.NewV7()

	s.svc.FeatureFlags = roleFlagService(false, s.wsID)
	if err := s.svc.EnqueueAppDecisionRun(ctx, issueID, role.ID, actor, requestID, "approved"); !errors.Is(err, ErrChatTaskAgentNoRuntime) {
		t.Fatalf("flag-off Role decision err = %v, want ErrChatTaskAgentNoRuntime", err)
	}

	s.svc.FeatureFlags = roleFlagService(true, s.wsID)
	if err := s.svc.EnqueueAppDecisionRun(ctx, issueID, role.ID, actor, requestID, "approved"); err != nil {
		t.Fatalf("flag-on Role decision: %v", err)
	}

	var taskID string
	if err := s.pool.QueryRow(ctx,
		`SELECT id FROM agent_task_queue WHERE issue_id = $1 AND agent_id = $2 ORDER BY created_at DESC LIMIT 1`,
		issueID, role.ID).Scan(&taskID); err != nil {
		t.Fatalf("load decision task: %v", err)
	}
	task, err := s.qq.GetAgentTask(ctx, util.MustParseUUID(taskID))
	if err != nil {
		t.Fatalf("load decision task row: %v", err)
	}
	if task.TierID != tier.ID {
		t.Errorf("tier_id = %s, want %s", util.UUIDToString(task.TierID), util.UUIDToString(tier.ID))
	}
	if task.RuntimeID != rt {
		t.Errorf("runtime_id = %s, want %s", util.UUIDToString(task.RuntimeID), util.UUIDToString(rt))
	}
	if !task.ModelOverride.Valid || task.ModelOverride.String != "m-"+tier.Name {
		t.Errorf("model_override = %+v, want %q", task.ModelOverride, "m-"+tier.Name)
	}
}
