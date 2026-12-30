package service

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/events"
	"github.com/multica-ai/multica/server/internal/testutil"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

func issueWithMetadata(t *testing.T, md map[string]any) db.Issue {
	t.Helper()
	raw, err := json.Marshal(md)
	if err != nil {
		t.Fatalf("marshal metadata: %v", err)
	}
	return db.Issue{Metadata: raw}
}

func TestPinnedTierIDFromIssue(t *testing.T) {
	cases := []struct {
		name string
		md   map[string]any
		want string
	}{
		{"unset", map[string]any{}, ""},
		{"empty string", map[string]any{IssueMetadataKeyPinnedTierID: ""}, ""},
		{"pinned", map[string]any{IssueMetadataKeyPinnedTierID: "tier-b"}, "tier-b"},
		{"non-string ignored", map[string]any{IssueMetadataKeyPinnedTierID: 42}, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := pinnedTierIDFromIssue(issueWithMetadata(t, c.md))
			if got != c.want {
				t.Fatalf("got %q want %q", got, c.want)
			}
		})
	}
	if got := pinnedTierIDFromIssue(db.Issue{Metadata: nil}); got != "" {
		t.Fatalf("got %q", got)
	}
	_ = pgtype.UUID{}
}

func TestTierFailureCountFromIssue(t *testing.T) {
	cases := []struct {
		name   string
		md     map[string]any
		tierID string
		want   int
	}{
		{"missing", map[string]any{}, "t1", 0},
		{"float", map[string]any{"tier_failures_t1": float64(2)}, "t1", 2},
		{"int", map[string]any{"tier_failures_t1": 3}, "t1", 3},
		{"int64", map[string]any{"tier_failures_t1": int64(1)}, "t1", 1},
		{"other tier", map[string]any{"tier_failures_t1": float64(2)}, "t2", 0},
		{"non-numeric", map[string]any{"tier_failures_t1": "two"}, "t1", 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := tierFailureCountFromIssue(issueWithMetadata(t, c.md), c.tierID)
			if got != c.want {
				t.Fatalf("got %d want %d", got, c.want)
			}
		})
	}
}

func TestTierFailureCountKey(t *testing.T) {
	if got := tierFailureCountKey("abc"); got != "tier_failures_abc" {
		t.Fatalf("got %q", got)
	}
}

func TestApplyCardTierPinToOverride(t *testing.T) {
	pinnedIssue := issueWithMetadata(t, map[string]any{IssueMetadataKeyPinnedTierID: "00000000-0000-0000-0000-000000000001"})
	unpinnedIssue := issueWithMetadata(t, map[string]any{})

	t.Run("explicit tier wins over pin", func(t *testing.T) {
		override := TierTriggerOverride{TierID: util.MustParseUUID("00000000-0000-0000-0000-000000000002")}
		got := applyCardTierPinToOverride(pinnedIssue, override)
		if util.UUIDToString(got.TierID) != "00000000-0000-0000-0000-000000000002" {
			t.Fatalf("got %s", util.UUIDToString(got.TierID))
		}
	})

	t.Run("pinned applied when no explicit tier", func(t *testing.T) {
		override := TierTriggerOverride{}
		got := applyCardTierPinToOverride(pinnedIssue, override)
		if util.UUIDToString(got.TierID) != "00000000-0000-0000-0000-000000000001" {
			t.Fatalf("got %s", util.UUIDToString(got.TierID))
		}
	})

	t.Run("unpinned leaves override untouched", func(t *testing.T) {
		override := TierTriggerOverride{}
		got := applyCardTierPinToOverride(unpinnedIssue, override)
		if got.TierID.Valid {
			t.Fatalf("expected invalid, got %s", util.UUIDToString(got.TierID))
		}
	})
}

func TestRecordCardTierFailure_Integration(t *testing.T) {
	pool := sharedTestPool(t)
	q := db.New(pool)
	fx := testutil.New(pool, "", "")
	fx.UserID = fx.User(t, "pin tester", "pin-"+time.Now().Format("150405.000000000")+"@multica.test")
	fx.WorkspaceID = fx.Workspace(t, "pin ws", "pin-ws-"+time.Now().Format("150405.000000000"))
	fx.Member(t, fx.WorkspaceID, fx.UserID, "owner")
	issueID := fx.Issue(t, "pin issue", testutil.Cols{"workspace_id": fx.WorkspaceID})

	svc := NewTaskService(q, pool, nil, events.New())
	ctx := context.Background()
	issue, err := q.GetIssue(ctx, util.MustParseUUID(issueID))
	if err != nil {
		t.Fatalf("get issue: %v", err)
	}

	svc.recordCardTierFailure(ctx, issue, "tier-a", "tier-b")
	issue, _ = q.GetIssue(ctx, util.MustParseUUID(issueID))
	if got := tierFailureCountFromIssue(issue, "tier-a"); got != 1 {
		t.Fatalf("count after 1: %d", got)
	}
	if got := pinnedTierIDFromIssue(issue); got != "" {
		t.Fatalf("unexpected pin: %s", got)
	}

	svc.recordCardTierFailure(ctx, issue, "tier-a", "tier-b")
	issue, _ = q.GetIssue(ctx, util.MustParseUUID(issueID))
	if got := tierFailureCountFromIssue(issue, "tier-a"); got != 2 {
		t.Fatalf("count after 2: %d", got)
	}
	if got := pinnedTierIDFromIssue(issue); got != "tier-b" {
		t.Fatalf("pin: %q", got)
	}

	issue2ID := fx.Issue(t, "pin issue 2", testutil.Cols{"workspace_id": fx.WorkspaceID})
	issue2, _ := q.GetIssue(ctx, util.MustParseUUID(issue2ID))
	svc.recordCardTierFailure(ctx, issue2, "tier-x", "")
	svc.recordCardTierFailure(ctx, issue2, "tier-x", "")
	issue2, _ = q.GetIssue(ctx, util.MustParseUUID(issue2ID))
	if got := pinnedTierIDFromIssue(issue2); got != "" {
		t.Fatalf("unexpected pin: %s", got)
	}
}

func TestUnpinCardTierOnRecovery_Integration(t *testing.T) {
	pool := sharedTestPool(t)
	q := db.New(pool)
	fx := testutil.New(pool, "", "")
	fx.UserID = fx.User(t, "pin tester2", "pin2-"+time.Now().Format("150405.000000000")+"@multica.test")
	fx.WorkspaceID = fx.Workspace(t, "pin ws2", "pin-ws2-"+time.Now().Format("150405.000000000"))
	fx.Member(t, fx.WorkspaceID, fx.UserID, "owner")
	issueID := fx.Issue(t, "pin issue", testutil.Cols{"workspace_id": fx.WorkspaceID, "metadata": map[string]any{IssueMetadataKeyPinnedTierID: "tier-b"}})

	svc := NewTaskService(q, pool, nil, events.New())
	ctx := context.Background()
	issue, err := q.GetIssue(ctx, util.MustParseUUID(issueID))
	if err != nil {
		t.Fatalf("get issue: %v", err)
	}

	svc.unpinCardTierOnRecovery(ctx, issue, "tier-a")
	issue, _ = q.GetIssue(ctx, util.MustParseUUID(issueID))
	if got := pinnedTierIDFromIssue(issue); got != "tier-b" {
		t.Fatalf("pin changed: %q", got)
	}

	svc.unpinCardTierOnRecovery(ctx, issue, "tier-b")
	issue, _ = q.GetIssue(ctx, util.MustParseUUID(issueID))
	if got := pinnedTierIDFromIssue(issue); got != "" {
		t.Fatalf("pin not cleared: %q", got)
	}
}
