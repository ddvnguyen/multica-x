package service

// M-1015: DB-backed tests for the hour_quota lease lifecycle fixes — the
// resolver's open-lease lookup checks every enabled member (not only the
// first), the lease opens at task start, a pre-session failure rolls it back,
// and a real completion touches (counts) it so a rollback can no longer drop
// it.

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

func m1015HourQuotaTier(t *testing.T, tierID string) db.ModelTier {
	t.Helper()
	ctx := context.Background()
	pool := sharedTestPool(t)
	if _, err := pool.Exec(ctx,
		`UPDATE model_tier SET cost_model = 'hour_quota', cost_config = '{"session_window_minutes":60,"credit_cost_usd":1.5,"min_remaining_minutes":5}'::jsonb WHERE id = $1`,
		util.MustParseUUID(tierID),
	); err != nil {
		t.Fatalf("configure hour_quota tier: %v", err)
	}
	tier, err := db.New(pool).GetModelTierByID(ctx, util.MustParseUUID(tierID))
	if err != nil {
		t.Fatalf("load tier: %v", err)
	}
	return tier
}

func TestM1015OpenHourQuotaLeaseChecksAllEnabledMembers(t *testing.T) {
	ctx := context.Background()
	pool := sharedTestPool(t)
	qq, _, rtA, rtB, tierA, _ := tierTestSetup(t, 99)
	tier := m1015HourQuotaTier(t, tierA)
	_ = qq.DeleteModelTierMembersByTier(ctx, tier.ID)

	m0 := seedTierMember(t, qq, tierA, rtA, "codebuddy", "model-a", 0, 1)
	m1 := seedTierMember(t, qq, tierA, rtB, "codebuddy", "model-a", 1, 1)
	now := time.Now()
	lease, err := qq.CreateTierSessionLease(ctx, db.CreateTierSessionLeaseParams{
		WorkspaceID:   tier.WorkspaceID,
		TierID:        tier.ID,
		TierMemberID:  m1.ID,
		RuntimeID:     util.MustParseUUID(rtB),
		Model:         "model-a",
		StartedAt:     pgtype.Timestamptz{Time: now, Valid: true},
		ExpiresAt:     pgtype.Timestamptz{Time: now.Add(40 * time.Minute), Valid: true},
		CreditCostUsd: m1015Numeric(t, "1.5"),
	})
	if err != nil {
		t.Fatalf("create lease: %v", err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM tier_session_lease WHERE id = $1`, lease.ID)
	})

	svc := newTierTestService(pool, qq)
	// Members[0] has no lease; the open window on the second enabled member
	// must still count as an open window for the tier.
	got := svc.openHourQuotaLease(ctx, tier, []db.ModelTierMember{m0, m1})
	if got == nil || !got.Active {
		t.Fatalf("openHourQuotaLease = %+v, want active lease from second enabled member", got)
	}
	if got.RemainingSec <= 0 {
		t.Fatalf("remaining seconds = %d, want > 0", got.RemainingSec)
	}
	// A disabled member's lease is not considered.
	disabled := m1
	disabled.Enabled = false
	if got := svc.openHourQuotaLease(ctx, tier, []db.ModelTierMember{m0, disabled}); got != nil {
		t.Fatalf("openHourQuotaLease = %+v with disabled lease holder, want nil", got)
	}
}

func m1015Numeric(t *testing.T, s string) pgtype.Numeric {
	t.Helper()
	var n pgtype.Numeric
	if err := n.Scan(s); err != nil {
		t.Fatalf("numeric %q: %v", s, err)
	}
	return n
}

func TestM1015LeaseLifecycleStartRollbackTouch(t *testing.T) {
	ctx := context.Background()
	pool := sharedTestPool(t)
	qq, _, rtA, _, tierA, _ := tierTestSetup(t, 99)
	tier := m1015HourQuotaTier(t, tierA)
	_ = qq.DeleteModelTierMembersByTier(ctx, tier.ID)
	member := seedTierMember(t, qq, tierA, rtA, "codebuddy", "model-a", 0, 1)
	task := db.AgentTaskQueue{
		TierID:       tier.ID,
		TierMemberID: member.ID,
		RuntimeID:    util.MustParseUUID(rtA),
		StartedAt:    pgtype.Timestamptz{Time: time.Now(), Valid: true},
	}
	cleanup := func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM tier_session_lease WHERE tier_member_id = $1`, member.ID)
	}
	t.Cleanup(cleanup)
	cleanup()

	// Start opens the paid window with task_count = 0 (visible in flight).
	if err := openTierSessionLeaseForTask(ctx, qq, task); err != nil {
		t.Fatalf("open lease at start: %v", err)
	}
	open, err := qq.OpenTierSessionLease(ctx, db.OpenTierSessionLeaseParams{TierMemberID: member.ID, Model: "model-a"})
	if err != nil {
		t.Fatalf("lease not opened at start: %v", err)
	}
	if open.TaskCount != 0 {
		t.Fatalf("fresh lease task_count = %d, want 0", open.TaskCount)
	}

	// A pre-session failure (429/offline/ghost) rolls back the empty window.
	if err := rollbackHourQuotaLeaseForTask(ctx, qq, task); err != nil {
		t.Fatalf("rollback empty lease: %v", err)
	}
	if _, err := qq.OpenTierSessionLease(ctx, db.OpenTierSessionLeaseParams{TierMemberID: member.ID, Model: "model-a"}); err == nil {
		t.Fatal("empty lease survived pre-session rollback")
	}

	// A real session failure/completion touches (counts) the window, and a
	// later rollback must not delete a window that served a task.
	if err := openTierSessionLeaseForTask(ctx, qq, task); err != nil {
		t.Fatalf("re-open lease at start: %v", err)
	}
	task.CompletedAt = pgtype.Timestamptz{Time: task.StartedAt.Time.Add(30 * time.Second), Valid: true}
	if err := touchHourQuotaLease(ctx, qq, task, "sess-1"); err != nil {
		t.Fatalf("touch lease: %v", err)
	}
	open, err = qq.OpenTierSessionLease(ctx, db.OpenTierSessionLeaseParams{TierMemberID: member.ID, Model: "model-a"})
	if err != nil {
		t.Fatalf("load touched lease: %v", err)
	}
	if open.TaskCount != 1 {
		t.Fatalf("touched lease task_count = %d, want 1", open.TaskCount)
	}
	if err := rollbackHourQuotaLeaseForTask(ctx, qq, task); err != nil {
		t.Fatalf("rollback after touch: %v", err)
	}
	if _, err := qq.OpenTierSessionLease(ctx, db.OpenTierSessionLeaseParams{TierMemberID: member.ID, Model: "model-a"}); err != nil {
		t.Fatal("rollback deleted a lease that had already served a task")
	}
}
