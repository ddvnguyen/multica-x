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

// pinIssueWithMetadata builds a card whose metadata holds md verbatim.
func pinIssueWithMetadata(t *testing.T, md map[string]any) db.Issue {
	t.Helper()
	raw, err := json.Marshal(md)
	if err != nil {
		t.Fatalf("marshal metadata: %v", err)
	}
	return db.Issue{Metadata: raw}
}

// pinFailureMetadata builds card metadata holding agent's counts the way the
// service stores them: one primitive string value, the JSON text of the counts.
func pinFailureMetadata(t *testing.T, agent string, counts map[string]int) map[string]any {
	t.Helper()
	raw, err := json.Marshal(counts)
	if err != nil {
		t.Fatalf("marshal counts: %v", err)
	}
	return map[string]any{"tier_failures_" + agent: string(raw)}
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
		{"string counts", map[string]any{key: `{"t1":2,"t2":1}`}, map[string]int{"t1": 2, "t2": 1}},
		{"malformed string ignored", map[string]any{key: `{"t1":`}, map[string]int{}},
		{"null string ignored", map[string]any{key: `null`}, map[string]int{}},
		{"nested object ignored", map[string]any{key: map[string]any{"t1": float64(2)}}, map[string]int{}},
		{"number ignored", map[string]any{key: float64(2)}, map[string]int{}},
		{"other agent key ignored", pinFailureMetadata(t, pinAgentB, map[string]int{"t1": 5}), map[string]int{}},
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
	issue := pinIssueWithMetadata(t, pinFailureMetadata(t, pinAgentA,
		map[string]int{pinTierX: 2, pinTierY: 1}))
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
	issue := pinIssueWithMetadata(t, pinFailureMetadata(t, pinAgentA, map[string]int{pinTierX: 2}))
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
	agentB := pinUUID(t, pinAgentB)
	issue := pinIssueWithMetadata(t, pinFailureMetadata(t, pinAgentA, map[string]int{pinTierX: 2}))
	if got := applyCardTierExclusions(issue, agentB, TierTriggerOverride{}); len(got.ExcludeTierIDs) != 0 || got.TierID.Valid {
		t.Fatalf("agent B inherited agent A's exclusion: %+v", got.ExcludeTierIDs)
	}
}

func TestApplyCardTierExclusionsLeavesExplicitAndChatAlone(t *testing.T) {
	agentA := pinUUID(t, pinAgentA)
	issue := pinIssueWithMetadata(t, pinFailureMetadata(t, pinAgentA, map[string]int{pinTierX: 2}))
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
	issue := pinIssueWithMetadata(t, pinFailureMetadata(t, pinAgentA, map[string]int{pinTierX: 2}))
	override := TierTriggerOverride{ExcludeTierIDs: map[string]bool{pinTierY: true}}
	got := applyCardTierExclusions(issue, agentA, override)
	if !got.ExcludeTierIDs[pinTierX] || !got.ExcludeTierIDs[pinTierY] {
		t.Fatalf("merge lost an exclusion: %v", got.ExcludeTierIDs)
	}
	if override.ExcludeTierIDs[pinTierX] {
		t.Fatalf("caller's exclusion map was mutated")
	}
}

// DB-backed: counts are stored as a primitive, excluded per agent, and a
// success clears only the tier it succeeded on.
func TestCardTierEscalated(t *testing.T) {
	agentA := pinUUID(t, pinAgentA)
	agentB := pinUUID(t, pinAgentB)
	key := cardTierEscalationKey(agentA)
	if cardTierEscalated(pinIssueWithMetadata(t, map[string]any{}), agentA) {
		t.Fatal("unset marker must not read as escalated")
	}
	if cardTierEscalated(pinIssueWithMetadata(t, map[string]any{key: ""}), agentA) {
		t.Fatal("empty marker must not read as escalated")
	}
	issue := pinIssueWithMetadata(t, map[string]any{key: "agent_provider_quota_limit"})
	if !cardTierEscalated(issue, agentA) {
		t.Fatal("non-empty marker must read as escalated")
	}
	if cardTierEscalated(issue, agentB) {
		t.Fatal("other agent must not inherit escalation marker")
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
	tierY := pinUUID(t, pinTierY)
	load := func() db.Issue {
		issue, err := q.GetIssue(ctx, util.MustParseUUID(issueID))
		if err != nil {
			t.Fatalf("get issue: %v", err)
		}
		return issue
	}
	excluded := func(agent pgtype.UUID) map[string]bool {
		return applyCardTierExclusions(load(), agent, TierTriggerOverride{}).ExcludeTierIDs
	}

	svc.recordCardTierFailure(ctx, load(), agentA, tierX)
	if len(excluded(agentA)) != 0 {
		t.Fatalf("excluded after one failure")
	}
	svc.recordCardTierFailure(ctx, load(), agentA, tierX)
	if !excluded(agentA)[pinTierX] {
		t.Fatalf("not excluded after two failures")
	}
	if len(excluded(agentB)) != 0 {
		t.Fatalf("agent B excluded by agent A's failures")
	}
	md := util.JSONObjectOrEmpty(load().Metadata)
	if _, ok := md[cardTierFailuresKey(agentA)].(string); !ok {
		t.Fatalf("stored count is not a primitive string: %T", md[cardTierFailuresKey(agentA)])
	}

	// A failure on Y, then a success on Y: X keeps its exclusion, Y is cleared.
	svc.recordCardTierFailure(ctx, load(), agentA, tierY)
	clearCardTierFailuresInTx(ctx, q, db.AgentTaskQueue{
		IssueID: util.MustParseUUID(issueID), AgentID: agentA, TierID: tierY,
	})
	if got := cardTierFailureCounts(load(), agentA); got[pinTierY] != 0 || got[pinTierX] != 2 {
		t.Fatalf("success on Y changed the wrong counts: %v", got)
	}
	if !excluded(agentA)[pinTierX] {
		t.Fatalf("success on another tier lifted X's exclusion")
	}

	// A success on X by agent A clears X's count; the key goes once empty.
	clearCardTierFailuresInTx(ctx, q, db.AgentTaskQueue{
		IssueID: util.MustParseUUID(issueID), AgentID: agentA, TierID: tierX,
	})
	if len(excluded(agentA)) != 0 {
		t.Fatalf("success on X did not clear its exclusion")
	}
	if _, ok := util.JSONObjectOrEmpty(load().Metadata)[cardTierFailuresKey(agentA)]; ok {
		t.Fatalf("empty counts must remove the metadata key")
	}
}

func TestCardTierFailureCountsExpireAfterTTL(t *testing.T) {
	agentA := pinUUID(t, pinAgentA)
	now := time.Now()
	const pinTierZ = "00000000-0000-0000-0000-0000000000e1"
	countsJSON, err := json.Marshal(map[string]int{pinTierX: 2, pinTierY: 2, pinTierZ: 1})
	if err != nil {
		t.Fatalf("marshal counts: %v", err)
	}
	tsJSON, err := json.Marshal(map[string]int64{
		pinTierX: now.Add(-cardTierFailureTTL - time.Second).Unix(), // tripped & expired -> downgrades to 1
		pinTierY: now.Add(-cardTierFailureTTL + time.Minute).Unix(), // tripped & fresh -> stays 2
		pinTierZ: now.Add(-cardTierFailureTTL - time.Hour).Unix(),   // count 1 & old -> stays 1 (slow failures still trip)
	})
	if err != nil {
		t.Fatalf("marshal timestamps: %v", err)
	}
	issue := pinIssueWithMetadata(t, map[string]any{
		cardTierFailuresKey(agentA):   string(countsJSON),
		cardTierFailuresAtKey(agentA): string(tsJSON),
	})
	got := cardTierFailureCountsAt(issue, agentA, now)
	if got[pinTierX] != cardTierFailureThreshold-1 {
		t.Fatalf("expired tripped tier %s count = %d, want %d (released, 1 more failure re-trips)", pinTierX, got[pinTierX], cardTierFailureThreshold-1)
	}
	if got[pinTierY] != 2 {
		t.Fatalf("fresh tripped tier %s count = %d, want 2", pinTierY, got[pinTierY])
	}
	if got[pinTierZ] != 1 {
		t.Fatalf("slow failure tier %s count = %d, want 1 (must not expire count 1)", pinTierZ, got[pinTierZ])
	}
	for _, id := range []string{pinTierX, pinTierZ} {
		if got[id] >= cardTierFailureThreshold {
			t.Fatalf("tier %s should not be excluded at count %d", id, got[id])
		}
	}
}
