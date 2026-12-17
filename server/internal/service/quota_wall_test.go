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
	"github.com/multica-ai/multica/server/pkg/dbid"
	"github.com/multica-ai/multica/server/pkg/taskfailure"
)

func TestQuotaWallGateMode(t *testing.T) {
	t.Setenv(quotaWallGateFlag, "")
	if got := quotaWallGateMode(); got != "log" {
		t.Fatalf("default mode = %s, want log", got)
	}
	for raw, want := range map[string]string{"on": "on", " LOG ": "log", "off": "off", "typo": "log"} {
		t.Setenv(quotaWallGateFlag, raw)
		if got := quotaWallGateMode(); got != want {
			t.Errorf("mode %q = %s, want %s", raw, got, want)
		}
	}
}

func TestQuotaAccountKeySuffix(t *testing.T) {
	owner := util.MustParseUUID("11111111-1111-8111-8111-111111111111")
	runtimeID := util.MustParseUUID("22222222-2222-8222-8222-222222222222")
	if got := quotaAccountKeySuffix(db.AgentRuntime{ID: runtimeID, OwnerID: pgtype.UUID{}}); got != "runtime:"+util.UUIDToString(runtimeID) {
		t.Fatalf("ownerless key = %s, want runtime fallback", got)
	}
	if got := quotaAccountKeySuffix(db.AgentRuntime{ID: runtimeID, OwnerID: owner}); got != util.UUIDToString(owner) {
		t.Fatalf("owned key = %s, want owner id", got)
	}
	rt := db.AgentRuntime{ID: runtimeID, OwnerID: owner, Metadata: []byte(`{"quota_account_key":"claude-shared"}`)}
	if got := quotaAccountKeySuffix(rt); got != "claude-shared" {
		t.Fatalf("override key = %s, want claude-shared", got)
	}
}

// A provider that states a wall-clock reset relative to the failure must not
// be re-parsed against read time: after the reset has passed, "resets 9:10am"
// would otherwise roll to tomorrow and re-open a live wall.
func TestTierFailureAnchorForQuotaReset(t *testing.T) {
	failedAt := time.Date(2026, 12, 16, 8, 0, 0, 0, time.UTC)
	task := db.AgentTaskQueue{CompletedAt: pgtype.Timestamptz{Time: failedAt, Valid: true}}
	if got := tierFailureAnchor(task); !got.Equal(failedAt) {
		t.Fatalf("anchor = %v, want completed_at %v", got, failedAt)
	}
	msg := "You've hit your 5-hour limit · resets 9:10am (UTC)"
	want := time.Date(2026, 12, 16, 9, 10, 0, 0, time.UTC)
	got := tierCooldownUntil(taskfailure.ReasonAgentProviderQuotaLimit.String(), msg, failedAt)
	if !got.Equal(want) {
		t.Fatalf("resume = %v, want %v", got, want)
	}
	// The started_at/created_at fallbacks keep sweeper-reported rows anchored.
	task.CompletedAt = pgtype.Timestamptz{}
	task.StartedAt = pgtype.Timestamptz{Time: failedAt.Add(-time.Minute), Valid: true}
	if got := tierFailureAnchor(task); !got.Equal(failedAt.Add(-time.Minute)) {
		t.Fatalf("started_at fallback = %v", got)
	}
}

// Acceptance (b)/(c)/(d): two workspaces on one owner account share the wall;
// machine triggers defer while a member's own action does not; a second
// trigger coalesces into the existing deferred row.
func TestQuotaWallDefersMachineTriggersAcrossWorkspaces(t *testing.T) {
	pool := sharedTestPool(t)
	ctx := context.Background()
	t.Setenv(quotaWallGateFlag, "on")

	fx := testutil.New(pool, "", "")
	fx.UserID = fx.User(t, "qw owner", fmt.Sprintf("qw-owner-%d@multica.test", time.Now().UnixNano()))
	fx.WorkspaceID = fx.Workspace(t, "qw ws A", fmt.Sprintf("qw-ws-a-%d", time.Now().UnixNano()))
	fx.Member(t, fx.WorkspaceID, fx.UserID, "owner")
	rtA := fx.Runtime(t, "qw rt A")
	otherWS := fx.Workspace(t, "qw ws B", fmt.Sprintf("qw-ws-b-%d", time.Now().UnixNano()))
	fx.Member(t, otherWS, fx.UserID, "owner")
	rtB := fx.Runtime(t, "qw rt B")

	// One Claude account: same provider and owner across both workspaces.
	ownerUUID := util.MustParseUUID(fx.UserID)
	for _, raw := range []string{rtA, rtB} {
		if _, err := pool.Exec(ctx,
			`UPDATE agent_runtime SET provider = 'claude', owner_id = $1 WHERE id = $2`,
			ownerUUID, util.MustParseUUID(raw)); err != nil {
			t.Fatalf("set account on runtime: %v", err)
		}
	}
	agentA := util.MustParseUUID(fx.Agent(t, "qw agent A", rtA))
	agentB := util.MustParseUUID(fx.Agent(t, "qw agent B", rtB))
	issueA := util.MustParseUUID(fx.Issue(t, "qw issue A", testutil.Cols{
		"priority": "urgent", "assignee_type": "agent", "assignee_id": util.UUIDToString(agentA),
	}))
	issueB := util.MustParseUUID(fx.Issue(t, "qw issue B", testutil.Cols{
		"priority": "urgent", "assignee_type": "agent", "assignee_id": util.UUIDToString(agentB),
	}))

	failedAt := time.Now().UTC().Add(-2 * time.Hour)
	// A dateless reset: parsed against the failure (earlier today), the wall
	// ended an hour ago; parsed against read time it rolls to tomorrow.
	// The clock must be a real 12-hour clock (hour 1-12 + am/pm): the parser
	// rejects 24-hour values, so formatting failedAt.Hour() verbatim made this
	// test fail whenever the failure hour was 13-23 or 0 UTC.
	hour12 := failedAt.Hour() % 12
	if hour12 == 0 {
		hour12 = 12
	}
	meridiem := "am"
	if failedAt.Hour() >= 12 {
		meridiem = "pm"
	}
	msg := fmt.Sprintf("You've hit your 5-hour limit · resets %02d:%02d%s (UTC)",
		hour12, failedAt.Minute(), meridiem)
	if _, err := pool.Exec(ctx,
		`INSERT INTO agent_task_queue (id, agent_id, runtime_id, status, priority, failure_reason, error, completed_at)
		  VALUES ($1, $2, $3, 'failed', 1, $4, $5, $6)`,
		dbid.NewV7(), agentA, util.MustParseUUID(rtA),
		taskfailure.ReasonAgentProviderQuotaLimit.String(), msg, failedAt); err != nil {
		t.Fatalf("seed quota failure: %v", err)
	}

	qq := db.New(pool)
	svc := &TaskService{Queries: qq, TxStarter: pool}

	// The account key resolves identically in both workspaces, and the wall is
	// visible from the failure-free workspace.
	rtARow, err := qq.GetAgentRuntime(ctx, util.MustParseUUID(rtA))
	if err != nil {
		t.Fatalf("load runtime A: %v", err)
	}
	rtBRow, err := qq.GetAgentRuntime(ctx, util.MustParseUUID(rtB))
	if err != nil {
		t.Fatalf("load runtime B: %v", err)
	}
	if quotaAccountKeySuffix(rtARow) != quotaAccountKeySuffix(rtBRow) {
		t.Fatalf("account keys differ across workspaces: %s vs %s", quotaAccountKeySuffix(rtARow), quotaAccountKeySuffix(rtBRow))
	}
	if _, walled := svc.quotaResumeAt(ctx, rtBRow.Provider, quotaAccountKeySuffix(rtBRow)); !walled {
		t.Fatal("workspace B does not see the wall armed by workspace A")
	}

	// The originating workspace sees its own wall too.
	originating := svc.checkQuotaWall(ctx, util.MustParseUUID(fx.WorkspaceID), agentA, issueA, util.MustParseUUID(rtA), false)
	if !originating.fireAt.Valid {
		t.Fatal("failure's own workspace did not see the wall")
	}

	// Agent-authored mention in workspace B is deferred.
	mechanical := svc.checkQuotaWall(ctx, util.MustParseUUID(otherWS), agentB, issueB, util.MustParseUUID(rtB), false)
	if !mechanical.fireAt.Valid {
		t.Fatal("machine trigger fired into a live wall")
	}
	if got := mechanical.fireAt.Time.Sub(time.Now()); got < 90*time.Second {
		t.Fatalf("deferral only %s out, want resume + 2m", got)
	}

	// The member's own action is never deferred.
	human := svc.checkQuotaWall(ctx, util.MustParseUUID(otherWS), agentB, issueB, util.MustParseUUID(rtB), true)
	if human.fireAt.Valid {
		t.Fatal("member-authored run was deferred")
	}

	// Once a deferred row exists, a second machine trigger coalesces into it.
	params := db.CreateAgentTaskParams{AgentID: agentB, IssueID: issueB, RuntimeID: util.MustParseUUID(rtB)}
	mechanical.apply(&params, nil)
	if _, err := qq.CreateAgentTask(ctx, params); err != nil {
		t.Fatalf("create deferred row: %v", err)
	}
	second := svc.checkQuotaWall(ctx, util.MustParseUUID(otherWS), agentB, issueB, util.MustParseUUID(rtB), false)
	if !second.existing {
		t.Fatal("second trigger did not coalesce into the deferred row")
	}
}
