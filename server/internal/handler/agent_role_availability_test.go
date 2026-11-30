package handler

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/multica-ai/multica/server/internal/featureflags"
	"github.com/multica-ai/multica/server/internal/testutil"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

func availabilityOf(t *testing.T, response []AgentResponse, id string) string {
	t.Helper()
	for _, agent := range response {
		if agent.ID == id {
			return agent.RuntimeAvailability
		}
	}
	t.Fatalf("agent %s missing from list", id)
	return ""
}

func TestMergeRoleRuntimeSignal(t *testing.T) {
	now := time.Date(2026, time.November, 30, 12, 0, 0, 0, time.UTC)
	recent := pgtype.Timestamptz{Time: now.Add(-time.Minute), Valid: true}
	stale := pgtype.Timestamptz{Time: now.Add(-10 * time.Minute), Valid: true}
	const agentID = "00000000-0000-0000-0000-000000000681"
	signal := func(status string, seen pgtype.Timestamptz) db.ListRoleRuntimeSignalsRow {
		return db.ListRoleRuntimeSignalsRow{
			AgentID:           util.MustParseUUID(agentID),
			RuntimeStatus:     pgtype.Text{String: status, Valid: status != ""},
			RuntimeLastSeenAt: seen,
		}
	}

	t.Run("online wins over weaker buckets regardless of row order", func(t *testing.T) {
		result := map[string]string{agentID: "offline"}
		mergeRoleRuntimeSignal(result, agentID, signal("offline", stale), now)
		mergeRoleRuntimeSignal(result, agentID, signal("offline", recent), now)
		mergeRoleRuntimeSignal(result, agentID, signal("online", recent), now)
		mergeRoleRuntimeSignal(result, agentID, signal("offline", recent), now)
		if result[agentID] != "online" {
			t.Fatalf("availability = %q, want online", result[agentID])
		}
	})

	t.Run("unstable beats offline but not online", func(t *testing.T) {
		result := map[string]string{agentID: "offline"}
		mergeRoleRuntimeSignal(result, agentID, signal("offline", stale), now)
		mergeRoleRuntimeSignal(result, agentID, signal("offline", recent), now)
		if result[agentID] != "unstable" {
			t.Fatalf("availability = %q, want unstable", result[agentID])
		}
		mergeRoleRuntimeSignal(result, agentID, signal("online", recent), now)
		mergeRoleRuntimeSignal(result, agentID, signal("offline", recent), now)
		if result[agentID] != "online" {
			t.Fatalf("availability = %q, want online after stronger signal", result[agentID])
		}
	})

	t.Run("stale and missing runtimes stay offline", func(t *testing.T) {
		result := map[string]string{agentID: "offline"}
		mergeRoleRuntimeSignal(result, agentID, signal("offline", stale), now)
		mergeRoleRuntimeSignal(result, agentID, signal("", pgtype.Timestamptz{}), now)
		if result[agentID] != "offline" {
			t.Fatalf("availability = %q, want offline", result[agentID])
		}
	})

	t.Run("signals for ineligible agents are ignored", func(t *testing.T) {
		result := map[string]string{}
		mergeRoleRuntimeSignal(result, agentID, signal("online", recent), now)
		if len(result) != 0 {
			t.Fatalf("result = %v, want empty", result)
		}
	})
}

func TestLoadRoleRuntimeAvailability_ExcludedAgents(t *testing.T) {
	workspaceID := "00000000-0000-0000-0000-000000000510"
	h := &Handler{}
	roleID := util.MustParseUUID("00000000-0000-0000-0000-000000000681")
	base := db.Agent{
		ID:          roleID,
		WorkspaceID: util.MustParseUUID(workspaceID),
		Subtype:     "role",
		TierRole:    pgtype.Text{String: "engineer", Valid: true},
	}
	archived := base
	archived.ArchivedAt = pgtype.Timestamptz{Time: time.Now(), Valid: true}
	bound := base
	bound.RuntimeID = util.MustParseUUID("00000000-0000-0000-0000-000000000682")
	plain := base
	plain.Subtype = "agent"
	noKey := base
	noKey.TierRole = pgtype.Text{}
	badKey := base
	badKey.TierRole = pgtype.Text{String: "Not A Slug", Valid: true}

	// Flag off: no eligible roles, so no query and no result even though the
	// handler has no Queries — this is the fail-closed shape.
	got, err := h.loadRoleRuntimeAvailability(context.Background(),
		[]db.Agent{base, plain}, workspaceID, time.Now())
	if err != nil {
		t.Fatalf("flag-off load: %v", err)
	}
	if len(got) != 0 {
		t.Fatalf("flag-off result = %v, want empty", got)
	}

	withFeatureFlag(t, h, featureflags.AgentRoleType, true)
	got, err = h.loadRoleRuntimeAvailability(context.Background(),
		[]db.Agent{archived, bound, plain, noKey, badKey}, workspaceID, time.Now())
	if err != nil {
		t.Fatalf("excluded load: %v", err)
	}
	if len(got) != 0 {
		t.Fatalf("excluded result = %v, want empty", got)
	}
}

// TestListAgents_RoleRuntimeAvailabilityFromTierMembers proves the end-to-end
// wire projection: a runtime-less Role gets the strongest liveness bucket of
// its role-keyed tier members, a Role with no tiers reads offline, and the
// same field is present on GetAgent.
func TestListAgents_RoleRuntimeAvailabilityFromTierMembers(t *testing.T) {
	if testHandler == nil {
		t.Skip("database not available")
	}
	withFeatureFlag(t, testHandler, featureflags.AgentRoleType, true)

	suffix := time.Now().Format("150405000000000")
	roleKey := "av" + suffix
	roleID := dbfx.Agent(t, "av-role-"+suffix, "", testutil.Cols{
		"subtype":         "role",
		"tier_role":       roleKey,
		"status":          "offline",
		"permission_mode": "private",
	})
	emptyRoleID := dbfx.Agent(t, "av-empty-role-"+suffix, "", testutil.Cols{
		"subtype":         "role",
		"tier_role":       "av-empty" + suffix,
		"status":          "offline",
		"permission_mode": "private",
	})
	runtimeID := dbfx.Runtime(t, "av-rt-"+suffix, testutil.Cols{
		"status": "online",
	})
	tierID := dbfx.Insert(t, "model_tier", testutil.Cols{
		"workspace_id":   testWorkspaceID,
		"name":           "av-tier-" + suffix,
		"idx":            0,
		"provider":       "avp",
		"model":          "avm",
		"provider_slots": 1,
		"enabled":        true,
		"manual_only":    false,
		"auto_pick":      true,
		"roles":          testutil.Raw("ARRAY['" + roleKey + "']::text[]"),
	})
	dbfx.Exec(t, `INSERT INTO model_tier_role (workspace_id, tier_id, role, idx)
		VALUES ($1, $2, $3, 0)`, testWorkspaceID, tierID, roleKey)
	dbfx.Insert(t, "model_tier_member", testutil.Cols{
		"tier_id":        tierID,
		"position":       0,
		"provider":       "avp",
		"model":          "avm",
		"runtime_id":     runtimeID,
		"provider_slots": 1,
		"enabled":        true,
	})

	var list []AgentResponse
	testutil.Call(t, testHandler.ListAgents,
		newRequest(http.MethodGet, "/api/agents", nil)).Want(http.StatusOK).JSON(&list)
	if got := availabilityOf(t, list, roleID); got != "online" {
		t.Fatalf("Role with online tier member: runtime_availability = %q, want online", got)
	}
	if got := availabilityOf(t, list, emptyRoleID); got != "offline" {
		t.Fatalf("Role with no tiers: runtime_availability = %q, want offline", got)
	}

	var detail AgentResponse
	testutil.Call(t, testHandler.GetAgent,
		withURLParam(newRequest(http.MethodGet, "/api/agents/"+roleID, nil), "id", roleID)).
		Want(http.StatusOK).JSON(&detail)
	if detail.RuntimeAvailability != "online" {
		t.Fatalf("GetAgent Role runtime_availability = %q, want online", detail.RuntimeAvailability)
	}

	// Flag off: the Role keeps the pre-M-682 shape (no coarse projection).
	withFeatureFlag(t, testHandler, featureflags.AgentRoleType, false)
	list = nil // omitempty leaves the field absent; do not reuse decoded rows
	testutil.Call(t, testHandler.ListAgents,
		newRequest(http.MethodGet, "/api/agents", nil)).Want(http.StatusOK).JSON(&list)
	if got := availabilityOf(t, list, roleID); got != "" {
		t.Fatalf("flag-off Role runtime_availability = %q, want empty", got)
	}
}

// TestRoleRuntimeAvailability_UnstableAndLegacyFallback covers the two
// non-happy paths: a recently dropped member runtime reads "unstable", and a
// tier with no member rows still uses its legacy tier.runtime_id.
func TestRoleRuntimeAvailability_UnstableAndLegacyFallback(t *testing.T) {
	if testHandler == nil {
		t.Skip("database not available")
	}
	withFeatureFlag(t, testHandler, featureflags.AgentRoleType, true)

	suffix := time.Now().Format("150405000000000")
	unstableKey := "au" + suffix
	legacyKey := "al" + suffix
	unstableRoleID := dbfx.Agent(t, "au-role-"+suffix, "", testutil.Cols{
		"subtype": "role", "tier_role": unstableKey, "permission_mode": "private",
	})
	legacyRoleID := dbfx.Agent(t, "al-role-"+suffix, "", testutil.Cols{
		"subtype": "role", "tier_role": legacyKey, "permission_mode": "private",
	})

	unstableRuntimeID := dbfx.Runtime(t, "au-rt-"+suffix, testutil.Cols{"status": "offline"})
	dbfx.Exec(t, `UPDATE agent_runtime SET last_seen_at = now() WHERE id = $1`, unstableRuntimeID)
	legacyRuntimeID := dbfx.Runtime(t, "al-rt-"+suffix, testutil.Cols{"status": "online"})
	legacyTierID := dbfx.Insert(t, "model_tier", testutil.Cols{
		"workspace_id": testWorkspaceID,
		"name":         "al-tier-" + suffix,
		"idx":          0,
		"provider":     "alp",
		"model":        "alm",
		"enabled":      true,
		"runtime_id":   legacyRuntimeID,
		"roles":        testutil.Raw("ARRAY['" + legacyKey + "']::text[]"),
	})
	dbfx.Exec(t, `INSERT INTO model_tier_role (workspace_id, tier_id, role, idx)
		VALUES ($1, $2, $3, 0)`, testWorkspaceID, legacyTierID, legacyKey)

	for _, tc := range []struct {
		roleKey string
		roleID  string
		want    string
	}{
		{unstableKey, unstableRoleID, "unstable"},
		{legacyKey, legacyRoleID, "online"},
	} {
		tierID := dbfx.Insert(t, "model_tier", testutil.Cols{
			"workspace_id": testWorkspaceID,
			"name":         "tier-" + tc.roleKey,
			"idx":          0,
			"provider":     "p",
			"model":        "m",
			"enabled":      true,
			"roles":        testutil.Raw("ARRAY['" + tc.roleKey + "']::text[]"),
		})
		dbfx.Exec(t, `INSERT INTO model_tier_role (workspace_id, tier_id, role, idx)
			VALUES ($1, $2, $3, 0)`, testWorkspaceID, tierID, tc.roleKey)
		if tc.want == "unstable" {
			dbfx.Insert(t, "model_tier_member", testutil.Cols{
				"tier_id": tierID, "position": 0, "provider": "p", "model": "m",
				"runtime_id": unstableRuntimeID, "enabled": true,
			})
		}
	}

	var list []AgentResponse
	testutil.Call(t, testHandler.ListAgents,
		newRequest(http.MethodGet, "/api/agents", nil)).Want(http.StatusOK).JSON(&list)
	if got := availabilityOf(t, list, unstableRoleID); got != "unstable" {
		t.Fatalf("recently dropped member: runtime_availability = %q, want unstable", got)
	}
	if got := availabilityOf(t, list, legacyRoleID); got != "online" {
		t.Fatalf("legacy tier runtime fallback: runtime_availability = %q, want online", got)
	}
}
