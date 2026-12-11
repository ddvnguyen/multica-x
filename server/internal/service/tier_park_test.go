package service

// M-838: a parked auto tier row waits for capacity, but not for hours. These
// tests pin the outcomes of the bounded park window added in tier_park.go:
// restamp onto an allow_fallback tier, fail as tier_exhausted with an
// explanatory issue comment, and leave an explicit pick waiting for its own
// tier.

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/internal/util"
	"github.com/multica-ai/multica/server/pkg/taskfailure"
)

type tierParkFixture struct {
	svc   *TaskService
	pool  *pgxpool.Pool
	q     *db.Queries
	agent db.Agent
	issue db.Issue
	task  db.AgentTaskQueue
	tierA string
	tierB string
	rtA   string
	rtB   string
}

// newTierParkFixture cools both of the agent's tiers and enqueues one parked
// task. Both tiers being cooled is the M-829 shape: every auto tier unavailable
// at once. explicitTierA picks tier A by name instead of resolving auto.
func newTierParkFixture(t *testing.T, explicitTierA bool) *tierParkFixture {
	t.Helper()
	ctx := context.Background()
	pool := sharedTestPool(t)
	q, agent, rtA, rtB, tierA, tierB, _ := tierTestSetupWithWorkspace(t, 1, "")
	svc := newTierTestService(pool, q)

	if _, err := pool.Exec(ctx,
		`UPDATE model_tier SET cooldown_until = now() + interval '12 hours' WHERE id = ANY($1)`,
		[]pgtype.UUID{util.MustParseUUID(tierA), util.MustParseUUID(tierB)},
	); err != nil {
		t.Fatalf("cool both tiers: %v", err)
	}

	issueID := util.MustParseUUID(newTierTestIssue(t, pool, agent))
	issue, err := q.GetIssue(ctx, issueID)
	if err != nil {
		t.Fatalf("load issue: %v", err)
	}
	override := TierTriggerOverride{}
	if explicitTierA {
		override.TierID = util.MustParseUUID(tierA)
	}
	task, err := svc.enqueueIssueTaskWithOverride(ctx, issue, pgtype.UUID{}, false, "", agent.OwnerID, pgtype.UUID{}, pgtype.Timestamptz{}, OriginDerived, false, override)
	if err != nil {
		t.Fatalf("enqueue parked task: %v", err)
	}
	t.Cleanup(func() {
		_, _ = q.CancelAgentTask(context.Background(), task.ID)
	})
	if task.RuntimeID.Valid || !task.TierParked {
		t.Fatalf("task runtime=%v parked=%v, want runtime-less parked row", task.RuntimeID, task.TierParked)
	}
	return &tierParkFixture{
		svc: svc, pool: pool, q: q, agent: agent, issue: issue, task: task,
		tierA: tierA, tierB: tierB, rtA: rtA, rtB: rtB,
	}
}

// ageTask moves the parked row's created_at past the bounded park window.
func (f *tierParkFixture) ageTask(t *testing.T, wait time.Duration) {
	t.Helper()
	if _, err := f.pool.Exec(context.Background(),
		`UPDATE agent_task_queue SET created_at = now() - $1::interval WHERE id = $2`,
		wait.String(), f.task.ID,
	); err != nil {
		t.Fatalf("age parked task: %v", err)
	}
}

// makeBFallback makes tier B a designated safety net that normal auto
// resolution would skip: manual_only with a free slot and the allow_fallback
// flag, while tier A stays cooled.
func (f *tierParkFixture) makeBFallback(t *testing.T) {
	t.Helper()
	if _, err := f.pool.Exec(context.Background(),
		`UPDATE model_tier SET manual_only = TRUE, allow_fallback = TRUE, cooldown_until = NULL WHERE id = $1`,
		util.MustParseUUID(f.tierB),
	); err != nil {
		t.Fatalf("flag tier B as fallback: %v", err)
	}
}

func (f *tierParkFixture) reloadTask(t *testing.T) db.AgentTaskQueue {
	t.Helper()
	row, err := f.q.GetAgentTask(context.Background(), f.task.ID)
	if err != nil {
		t.Fatalf("reload task: %v", err)
	}
	return row
}

// TestTierParkOverdueRestampsOntoFallbackTier pins outcome 1: after the park
// window, an auto row leaves its cooled tier list for the allow_fallback tier,
// even though that tier is manual_only and normal auto resolution skips it.
func TestTierParkOverdueRestampsOntoFallbackTier(t *testing.T) {
	f := newTierParkFixture(t, false)
	f.ageTask(t, DefaultTierParkTimeout+5*time.Minute)
	f.makeBFallback(t)

	stamped := f.svc.RestampRuntimelessTierTasks(context.Background())
	if len(stamped) != 1 || stamped[0].ID != f.task.ID {
		t.Fatalf("restamp sweep returned %d row(s), want the parked task", len(stamped))
	}
	row := f.reloadTask(t)
	if got := util.UUIDToString(row.TierID); got != f.tierB {
		t.Fatalf("restamped tier = %s, want fallback tier %s", got, f.tierB)
	}
	if got := util.UUIDToString(row.RuntimeID); got != f.rtB {
		t.Fatalf("restamped runtime = %s, want tier B runtime %s", got, f.rtB)
	}
	if row.TierParked {
		t.Fatal("restamped row is still parked")
	}
	if !row.TierQualityFallback {
		t.Fatal("restamped row did not record the quality fallback stamp")
	}
	if row.Status != "queued" {
		t.Fatalf("restamped status = %s, want queued", row.Status)
	}
}

// TestTierParkStillWaitingBeforeWindow pins the bound itself: before the window
// the row keeps waiting for its own tiers, even when a fallback tier is ready.
func TestTierParkStillWaitingBeforeWindow(t *testing.T) {
	f := newTierParkFixture(t, false)
	f.makeBFallback(t)

	if stamped := f.svc.RestampRuntimelessTierTasks(context.Background()); len(stamped) != 0 {
		t.Fatalf("restamp sweep stamped %d row(s) before the park window", len(stamped))
	}
	row := f.reloadTask(t)
	if row.Status != "queued" || !row.TierParked || row.RuntimeID.Valid {
		t.Fatalf("row status=%s parked=%v runtime=%v, want queued and parked", row.Status, row.TierParked, row.RuntimeID)
	}
}

// TestTierParkOverdueFailsTierExhausted pins outcome 2: with no fallback tier
// the row fails at the window instead of waiting out the cooldowns, and the
// issue carries a system comment naming the unavailable tiers.
func TestTierParkOverdueFailsTierExhausted(t *testing.T) {
	f := newTierParkFixture(t, false)
	f.ageTask(t, DefaultTierParkTimeout+5*time.Minute)

	if stamped := f.svc.RestampRuntimelessTierTasks(context.Background()); len(stamped) != 0 {
		t.Fatalf("restamp sweep stamped %d row(s), want a failed row", len(stamped))
	}
	row := f.reloadTask(t)
	if row.Status != "failed" {
		t.Fatalf("parked row status = %s, want failed", row.Status)
	}
	if got := row.FailureReason.String; got != taskfailure.ReasonTierExhausted.String() {
		t.Fatalf("failure reason = %q, want %q", got, taskfailure.ReasonTierExhausted)
	}
	if !strings.Contains(row.Error.String, "cooling until") {
		t.Fatalf("failure text does not name the cooling tiers: %q", row.Error.String)
	}
	if !strings.Contains(row.Error.String, "tier-a") {
		t.Fatalf("failure text does not name tier-a: %q", row.Error.String)
	}

	var comments int
	if err := f.pool.QueryRow(context.Background(),
		`SELECT count(*) FROM comment WHERE issue_id = $1 AND type = 'system' AND content LIKE '%No tier could take this task%'`,
		f.issue.ID,
	).Scan(&comments); err != nil {
		t.Fatalf("count system comments: %v", err)
	}
	if comments != 1 {
		t.Fatalf("issue system comments naming the exhausted tiers = %d, want 1", comments)
	}

	// Non-retryable: another sweep must not resurrect the row as a retry that
	// would park into the same cooled set.
	if stamped := f.svc.RestampRuntimelessTierTasks(context.Background()); len(stamped) != 0 {
		t.Fatalf("second sweep stamped %d row(s), want none", len(stamped))
	}
}

// TestTierParkExplicitPickKeepsWaiting pins the M-359 exemption: an explicit
// tier pick names its tier and waits for that tier's capacity, however long
// the park window is, and is never moved to a fallback tier or failed.
func TestTierParkExplicitPickKeepsWaiting(t *testing.T) {
	f := newTierParkFixture(t, true)
	if !f.task.TierExplicit {
		t.Fatal("precondition: explicit pick was not stamped tier_explicit")
	}
	f.ageTask(t, DefaultTierParkTimeout+5*time.Minute)
	f.makeBFallback(t)

	if stamped := f.svc.RestampRuntimelessTierTasks(context.Background()); len(stamped) != 0 {
		t.Fatalf("restamp sweep moved an explicit pick: %d row(s)", len(stamped))
	}
	row := f.reloadTask(t)
	if row.Status != "queued" || !row.TierParked {
		t.Fatalf("explicit row status=%s parked=%v, want queued and parked on its tier", row.Status, row.TierParked)
	}
	if got := util.UUIDToString(row.TierID); got != f.tierA {
		t.Fatalf("explicit row tier = %s, want its own tier %s", got, f.tierA)
	}
}
