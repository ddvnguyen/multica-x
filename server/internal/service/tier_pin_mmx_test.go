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

const (
	pinAgentA = "00000000-0000-0000-0000-00000000000a"
	pinAgentB = "00000000-0000-0000-0000-00000000000b"
	pinTierX  = "00000000-0000-0000-0000-0000000000c1"
	pinTierY  = "00000000-0000-0000-0000-0000000000d1"
)

func pinIssueWithMetadata(t *testing.T, md map[string]any) db.Issue {
	t.Helper()
	raw, err := json.Marshal(md)
	if err != nil {
		t.Fatalf("marshal metadata: %v", err)
	}
	return db.Issue{Metadata: raw}
}

func pinUUID(t *testing.T, s string) pgtype.UUID {
	t.Helper()
	u, err := util.ParseUUID(s)
	if err != nil {
		t.Fatalf("parse uuid %q: %v", s, err)
	}
	return u
}

func TestCardTierFailureCounts(t *testing.T) {
	agentA := pinUUID(t, pinAgentA)
	key := cardTierFailuresKey(agentA)
	cases := []struct {
		name string
		md   map[string]any
		want map[string]int
	}{
		{"unset", map[string]any{}, map[string]int{}},
		{"float", map[string]any{key: map[string]any{"t1": float64(2)}}, map[string]int{"t1": 2}},
		{"int", map[string]any{key: map[string]any{"t1": 3}}, map[string]int{"t1": 3}},
		{"int64", map[string]any{key: map[string]any{"t1": int64(1)}}, map[string]int{"t1": 1}},
		{"non-numeric dropped", map[string]any{key: map[string]any{"t1": "two"}}, map[string]int{}},
		{"non-object ignored", map[string]any{key: float64(2)}, map[string]int{}},
		{"other agent key ignored", map[string]any{"tier_failures_" + pinAgentB: map[string]any{"t1": float64(5)}}, map[string]int{}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := cardTierFailureCounts(pinIssueWithMetadata(t, c.md), agentA)
			if len(got) != len(c.want) {
				t.Fatalf("got %v want %v", got, c.want)
			}
			for k, v := range c.want {
				if got[k] != v {
					t.Fatalf("got %v want %v", got, c.want)
				}
			}
		})
	}
}

func TestCardExcludedTierIDsThreshold(t *testing.T) {
	agentA := pinUUID(t, pinAgentA)
	key := cardTierFailuresKey(agentA)
	issue := pinIssueWithMetadata(t, map[string]any{
		key: map[string]any{pinTierX: float64(2), pinTierY: float64(1)},
	})
	got := cardExcludedTierIDs(issue, agentA)
	if len(got) != 1 || got[0] != pinTierX {
		t.Fatalf("got %v, want only %s (two failures); one failure must not exclude", got, pinTierX)
	}
}

// A pin is a soft exclusion: the failed tier leaves the candidate set, but the
// override never names a tier, so the run is not tier_explicit and keeps
// failover, including on runtime-down.
func TestApplyCardTierExclusionsIsSoft(t *testing.T) {
	agentA := pinUUID(t, pinAgentA)
	issue := pinIssueWithMetadata(t, map[string]any{
		cardTierFailuresKey(agentA): map[string]any{pinTierX: float64(2)},
	})
	got := applyCardTierExclusions(issue, agentA, TierTriggerOverride{})
	if !got.ExcludeTierIDs[pinTierX] {
		t.Fatalf("failed tier not excluded: %v", got.ExcludeTierIDs)
	}
	if got.TierID.Valid {
		t.Fatalf("exclusion must not set TierID, got %s", util.UUIDToString(got.TierID))
	}
	if !got.IsZero() {
		t.Fatalf("exclusion must keep override IsZero (no explicit pick)")
	}
	if tierExplicitFlag(pinUUID(t, pinTierY), got).Valid {
		t.Fatalf("run stamped tier_explicit; it must stay on the failover path")
	}
}

// A second Role on the same card is not affected by the first Role's failures.
func TestApplyCardTierExclusionsPerAgent(t *testing.T) {
	agentA := pinUUID(t, pinAgentA)
	agentB := pinUUID(t, pinAgentB)
	issue := pinIssueWithMetadata(t, map[string]any{
		cardTierFailuresKey(agentA): map[string]any{pinTierX: float64(2)},
	})
	if got := applyCardTierExclusions(issue, agentB, TierTriggerOverride{}); len(got.ExcludeTierIDs) != 0 || got.TierID.Valid {
		t.Fatalf("agent B inherited agent A's exclusion: %+v", got.ExcludeTierIDs)
	}
}

func TestApplyCardTierExclusionsLeavesExplicitAndChatAlone(t *testing.T) {
	agentA := pinUUID(t, pinAgentA)
	issue := pinIssueWithMetadata(t, map[string]any{
		cardTierFailuresKey(agentA): map[string]any{pinTierX: float64(2)},
	})
	explicit := TierTriggerOverride{TierID: pinUUID(t, pinTierY)}
	if got := applyCardTierExclusions(issue, agentA, explicit); len(got.ExcludeTierIDs) != 0 {
		t.Fatalf("explicit pick was altered: %v", got.ExcludeTierIDs)
	}
	chat := TierTriggerOverride{ChatSessionID: pinUUID(t, pinTierY)}
	if got := applyCardTierExclusions(issue, agentA, chat); len(got.ExcludeTierIDs) != 0 {
		t.Fatalf("chat turn was altered: %v", got.ExcludeTierIDs)
	}
}

// Exclusions merge with failover exclusion sets instead of replacing them.
func TestApplyCardTierExclusionsMergesExisting(t *testing.T) {
	agentA := pinUUID(t, pinAgentA)
	issue := pinIssueWithMetadata(t, map[string]any{
		cardTierFailuresKey(agentA): map[string]any{pinTierX: float64(2)},
	})
	override := TierTriggerOverride{ExcludeTierIDs: map[string]bool{pinTierY: true}}
	got := applyCardTierExclusions(issue, agentA, override)
	if !got.ExcludeTierIDs[pinTierX] || !got.ExcludeTierIDs[pinTierY] {
		t.Fatalf("merge lost an exclusion: %v", got.ExcludeTierIDs)
	}
	if override.ExcludeTierIDs[pinTierX] {
		t.Fatalf("caller's exclusion map was mutated")
	}
}

func TestRecordAndClearCardTierFailures_Integration(t *testing.T) {
	pool := sharedTestPool(t)
	q := db.New(pool)
	fx := testutil.New(pool, "", "")
	fx.UserID = fx.User(t, "pin tester", "pin-"+time.Now().Format("150405.000000000")+"@multica.test")
	fx.WorkspaceID = fx.Workspace(t, "pin ws", "pin-ws-"+time.Now().Format("150405.000000000"))
	fx.Member(t, fx.WorkspaceID, fx.UserID, "owner")
	issueID := fx.Issue(t, "pin issue", testutil.Cols{"workspace_id": fx.WorkspaceID})

	svc := NewTaskService(q, pool, nil, events.New())
	ctx := context.Background()
	agentA := pinUUID(t, pinAgentA)
	agentB := pinUUID(t, pinAgentB)
	tierX := pinUUID(t, pinTierX)
	load := func() db.Issue {
		issue, err := q.GetIssue(ctx, util.MustParseUUID(issueID))
		if err != nil {
			t.Fatalf("get issue: %v", err)
		}
		return issue
	}

	svc.recordCardTierFailure(ctx, load(), agentA, tierX)
	if got := applyCardTierExclusions(load(), agentA, TierTriggerOverride{}); len(got.ExcludeTierIDs) != 0 {
		t.Fatalf("excluded after one failure: %v", got.ExcludeTierIDs)
	}
	svc.recordCardTierFailure(ctx, load(), agentA, tierX)
	if got := applyCardTierExclusions(load(), agentA, TierTriggerOverride{}); !got.ExcludeTierIDs[pinTierX] {
		t.Fatalf("not excluded after two failures: %v", got.ExcludeTierIDs)
	}
	if got := applyCardTierExclusions(load(), agentB, TierTriggerOverride{}); len(got.ExcludeTierIDs) != 0 {
		t.Fatalf("agent B excluded by agent A's failures: %v", got.ExcludeTierIDs)
	}

	// A success on a tier by agent A clears its counts.
	clearCardTierFailuresInTx(ctx, q, db.AgentTaskQueue{
		IssueID: util.MustParseUUID(issueID), AgentID: agentA, TierID: pinUUID(t, pinTierY),
	})
	if got := applyCardTierExclusions(load(), agentA, TierTriggerOverride{}); len(got.ExcludeTierIDs) != 0 {
		t.Fatalf("success did not clear counts: %v", got.ExcludeTierIDs)
	}
}
