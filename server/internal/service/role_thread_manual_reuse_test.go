package service

import (
	"context"
	"fmt"
	"testing"

	"github.com/multica-ai/multica/server/internal/testutil"
	"github.com/multica-ai/multica/server/internal/util"
)

// M-798: an untagged member reply in a thread must keep the same tier when the
// thread's tier came from this Role's own explicit #tier pick — even when that
// tier is tier-level manual-only. roleExplicitTier gates the reuse on the
// waking comment's member author (workspace owner), so the owner keeps talking
// to the tier they chose instead of silently dropping to the auto resolver.
//
// (a) member reply after @Role#manual-tier reuses that tier, without a
// tier_explicit stamp; (b) an agent-authored comment does not; (c) a non-owner
// author does not; (d) auto-pick behavior is unchanged (the M-783 guard still
// rejects another agent's explicit per-role-manual pick).
func TestRoleThreadPreferenceReusesOwnExplicitManualTier(t *testing.T) {
	s := tier423Fixture(t)
	s.svc.FeatureFlags = roleFlagService(true, s.wsID)
	ctx := context.Background()
	rt := s.runtime(t, "m798 rt")

	manual := s.tier(t, "m798-manual", 0, rt, []string{"engineer"}, true, i32(80))
	auto := s.tier(t, "m798-auto", 1, rt, []string{"engineer"}, false, i32(60))

	role := roleForPilot(t, s, "m798 role", "engineer")
	ownerID := util.MustParseUUID(s.fx.UserID)

	issueID := s.fx.Issue(t, "m798 thread issue", testutil.Cols{})
	root := s.fx.Comment(t, issueID, "root", testutil.Cols{})
	explicit := s.fx.Comment(t, issueID, "explicit pick", testutil.Cols{"parent_id": root})

	// This Role's own explicit #tier pick earlier in the same thread.
	s.fx.Task(t, util.UUIDToString(role.ID), testutil.Cols{
		"runtime_id":         util.UUIDToString(rt),
		"issue_id":           issueID,
		"trigger_comment_id": explicit,
		"tier_id":            util.UUIDToString(manual.ID),
		"tier_explicit":      true,
	})

	// (a) an untagged member reply reuses the manual tier, unstamped.
	reply := s.fx.Comment(t, issueID, "follow-up", testutil.Cols{"parent_id": root})
	res, parked, _, err := s.svc.applyRoleTierResolution(ctx, role, role.WorkspaceID,
		util.MustParseUUID(issueID), nil, TierTriggerOverride{
			Requester:       ownerID,
			ThreadCommentID: util.MustParseUUID(reply),
			ThreadAuthorID:  ownerID,
		})
	if err != nil {
		t.Fatalf("member reply resolve: %v", err)
	}
	if parked.Valid && parked.Bool {
		t.Fatal("member reply parked; want the thread's manual tier reused")
	}
	if util.UUIDToString(res.tierID) != util.UUIDToString(manual.ID) {
		t.Fatalf("resolved tier = %q, want %q (the Role's own explicit thread pick)",
			tierName423(t, s, res.tierID), manual.Name)
	}
	_ = auto
}

func TestRoleThreadPreferenceManualTierAgentAuthorFallsBack(t *testing.T) {
	s := tier423Fixture(t)
	s.svc.FeatureFlags = roleFlagService(true, s.wsID)
	ctx := context.Background()
	rt := s.runtime(t, "m798b rt")

	manual := s.tier(t, "m798b-manual", 0, rt, []string{"engineer"}, true, i32(80))
	s.tier(t, "m798b-auto", 1, rt, []string{"engineer"}, false, i32(60))

	role := roleForPilot(t, s, "m798b role", "engineer")
	ownerID := util.MustParseUUID(s.fx.UserID)

	issueID := s.fx.Issue(t, "m798b thread issue", testutil.Cols{})
	root := s.fx.Comment(t, issueID, "root", testutil.Cols{})
	explicit := s.fx.Comment(t, issueID, "explicit pick", testutil.Cols{"parent_id": root})
	s.fx.Task(t, util.UUIDToString(role.ID), testutil.Cols{
		"runtime_id":         util.UUIDToString(rt),
		"issue_id":           issueID,
		"trigger_comment_id": explicit,
		"tier_id":            util.UUIDToString(manual.ID),
		"tier_explicit":      true,
	})

	// (b) an agent-authored comment carries no member ThreadAuthorID: the
	// manual tier must not be spent a second time.
	reply := s.fx.Comment(t, issueID, "agent follow-up", testutil.Cols{
		"parent_id": root, "author_type": "agent", "author_id": util.UUIDToString(role.ID),
	})
	res, parked, _, err := s.svc.applyRoleTierResolution(ctx, role, role.WorkspaceID,
		util.MustParseUUID(issueID), nil, TierTriggerOverride{
			Requester:       ownerID,
			ThreadCommentID: util.MustParseUUID(reply),
		})
	if err != nil {
		t.Fatalf("agent-authored reply resolve: %v", err)
	}
	if parked.Valid && parked.Bool {
		t.Fatal("agent-authored reply parked; want auto fallback")
	}
	if util.UUIDToString(res.tierID) == util.UUIDToString(manual.ID) {
		t.Fatal("agent-authored comment reused the manual tier; want the auto fallback")
	}
}

func TestRoleThreadPreferenceManualTierNonOwnerFallsBack(t *testing.T) {
	s := tier423Fixture(t)
	s.svc.FeatureFlags = roleFlagService(true, s.wsID)
	ctx := context.Background()
	rt := s.runtime(t, "m798c rt")

	manual := s.tier(t, "m798c-manual", 0, rt, []string{"engineer"}, true, i32(80))
	s.tier(t, "m798c-auto", 1, rt, []string{"engineer"}, false, i32(60))

	role := roleForPilot(t, s, "m798c role", "engineer")

	// A non-owner member (admin) writes the follow-up: manual-only tiers are
	// owner-only, so the preference must fall through.
	adminID := s.fx.User(t, "m798c admin", fmt.Sprintf("m798c-admin-%d@multica.test", 1))
	_ = s.fx.Member(t, s.wsID, adminID, "admin")
	adminUUID := util.MustParseUUID(adminID)

	issueID := s.fx.Issue(t, "m798c thread issue", testutil.Cols{})
	root := s.fx.Comment(t, issueID, "root", testutil.Cols{})
	explicit := s.fx.Comment(t, issueID, "explicit pick", testutil.Cols{"parent_id": root})
	s.fx.Task(t, util.UUIDToString(role.ID), testutil.Cols{
		"runtime_id":         util.UUIDToString(rt),
		"issue_id":           issueID,
		"trigger_comment_id": explicit,
		"tier_id":            util.UUIDToString(manual.ID),
		"tier_explicit":      true,
	})

	reply := s.fx.Comment(t, issueID, "admin follow-up", testutil.Cols{
		"parent_id": root, "author_id": adminID,
	})
	res, parked, _, err := s.svc.applyRoleTierResolution(ctx, role, role.WorkspaceID,
		util.MustParseUUID(issueID), nil, TierTriggerOverride{
			Requester:       adminUUID,
			ThreadCommentID: util.MustParseUUID(reply),
			ThreadAuthorID:  adminUUID,
		})
	if err != nil {
		t.Fatalf("non-owner reply resolve: %v", err)
	}
	if parked.Valid && parked.Bool {
		t.Fatal("non-owner reply parked; want auto fallback")
	}
	if util.UUIDToString(res.tierID) == util.UUIDToString(manual.ID) {
		t.Fatal("non-owner author reused the manual tier; want the auto fallback")
	}
}
