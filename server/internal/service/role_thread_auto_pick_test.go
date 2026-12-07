package service

import (
	"context"
	"testing"

	"github.com/multica-ai/multica/server/internal/testutil"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// M-783 (live repro on M-768): an Owner mention of a Role with no #tier in a
// thread adopted the thread's earlier tier even though that tier is
// manual-only for this Role (model_tier_role.auto_pick=false). The thread soft
// preference (M-662) only validated the tier's existence/manual-only gate, so
// another agent's explicit pick — or this Role's own earlier run — promoted a
// per-role manual tier into an auto resolution, bypassing the per-role
// auto_pick rule that roleTierCandidates enforces.
//
// The preference may keep a thread's tier only when this Role itself picked it
// explicitly in that thread; anything else falls through to the auto resolver.
func TestRoleThreadPreferenceSkipsPerRoleManualTier(t *testing.T) {
	s := tier423Fixture(t)
	s.svc.FeatureFlags = roleFlagService(true, s.wsID)
	ctx := context.Background()
	rt := s.runtime(t, "m783 rt")

	manual := s.tier(t, "m783-manual", 0, rt, []string{"engineer", "management"}, false, i32(80))
	if err := s.qq.SetModelTierRoleAutoPick(ctx, db.SetModelTierRoleAutoPickParams{
		TierID: manual.ID, Role: "management", AutoPick: false,
	}); err != nil {
		t.Fatalf("make m783-manual manual for management: %v", err)
	}
	auto := s.tier(t, "m783-auto", 1, rt, []string{"management"}, false, i32(60))

	engineer := s.agentWithRole(t, "m783 engineer", rt, "engineer")
	mgmt := roleForPilot(t, s, "m783 management role", "management")
	requester := util.MustParseUUID(s.fx.UserID)

	issueID := s.fx.Issue(t, "m783 thread issue", testutil.Cols{})
	root := s.fx.Comment(t, issueID, "root", testutil.Cols{})
	reply := s.fx.Comment(t, issueID, "reply", testutil.Cols{"parent_id": root})

	// An Engineer explicit #tier pick earlier in the same thread. Its tier is
	// in the Management Role's list, but manual for it: the preference must not
	// carry it over to a plain Management Role mention.
	s.fx.Task(t, util.UUIDToString(engineer.ID), testutil.Cols{
		"runtime_id":         util.UUIDToString(rt),
		"issue_id":           issueID,
		"trigger_comment_id": root,
		"tier_id":            util.UUIDToString(manual.ID),
		"tier_explicit":      true,
	})

	res, parked, _, err := s.svc.applyRoleTierResolution(ctx, mgmt, mgmt.WorkspaceID,
		util.MustParseUUID(issueID), nil, TierTriggerOverride{
			Requester:       requester,
			ThreadCommentID: util.MustParseUUID(reply),
			ThreadAuthorID:  requester,
		})
	if err != nil {
		t.Fatalf("management role resolve in thread: %v", err)
	}
	if parked.Valid && parked.Bool {
		t.Fatal("management role parked; want an auto-pick on its auto-pickable tier")
	}
	if util.UUIDToString(res.tierID) != util.UUIDToString(auto.ID) {
		t.Fatalf("resolved tier = %q, want %q (the thread's manual tier must not leak into auto resolution)",
			tierName423(t, s, res.tierID), auto.Name)
	}
}
