package service

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/multica-ai/multica/server/internal/dispatch"
	"github.com/multica-ai/multica/server/internal/testutil"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// roleForPilotNoTiers is the production Role shape from M-595: subtype role, a
// role-keyed tier list, and use_tiers left false (nothing consults that field on
// the Role run path). The false value is what exposes the G3 handoff gate.
func roleForPilotNoTiers(t *testing.T, s *tier423Setup, name, roleKey string) db.Agent {
	t.Helper()
	id := util.MustParseUUID(s.fx.Agent(t, name, "", testutil.Cols{
		"subtype":   "role",
		"tier_role": roleKey,
		"use_tiers": false,
	}))
	role, err := s.qq.GetAgent(context.Background(), id)
	if err != nil {
		t.Fatalf("load role %s: %v", name, err)
	}
	return role
}

// M-597 G2. An agent actor (the Orchestrator) owns no member id: the handler
// threads memberActorUserID, which is deliberately invalid for actor_type=agent.
// The enqueue therefore authorized the Role with no requester at all and failed
// closed, so an agent-initiated assignment never produced a run even though the
// write boundary had authorised the same assignment against the human
// originator. The pick must be judged by that originator — and only by it: an
// issue with no resolvable human stays denied.
func TestRoleEnqueueForAgentActorUsesOriginator(t *testing.T) {
	s := tier423Fixture(t)
	s.svc.FeatureFlags = roleFlagService(true, s.wsID)
	ctx := context.Background()
	rt := s.runtime(t, "m597 g2 rt")
	tier := s.tier(t, "m597-g2-tier", 0, rt, []string{"engineer"}, false, i32(60))
	role := roleForPilotNoTiers(t, s, "m597 g2 role", "engineer")

	issued := util.MustParseUUID(s.fx.Issue(t, "m597 g2 issue", testutil.Cols{
		"assignee_type": "agent",
		"assignee_id":   util.UUIDToString(role.ID),
	}))
	issue, err := s.qq.GetIssue(ctx, issued)
	if err != nil {
		t.Fatalf("load issue: %v", err)
	}
	// This is the exact call dispatchIssueRun makes for an agent actor.
	task, err := s.svc.EnqueueTaskForIssueWithHandoff(ctx, issue, "", pgtype.UUID{})
	if err != nil {
		t.Fatalf("enqueue a Role for an agent actor: %v", err)
	}
	if util.UUIDToString(task.TierID) != util.UUIDToString(tier.ID) {
		t.Fatalf("tier = %s, want %s", util.UUIDToString(task.TierID), util.UUIDToString(tier.ID))
	}

	// No human anywhere in the chain: owner_fallback attributes the run, but it
	// is a degraded audit value and must not become a Role authorization grant.
	// An agent-created issue with no origin task carries no human anywhere in its
	// provenance chain.
	author := s.fx.Agent(t, "m597 g2 author", "")
	orphan := util.MustParseUUID(s.fx.Issue(t, "m597 g2 orphan issue", testutil.Cols{
		"assignee_type": "agent",
		"assignee_id":   util.UUIDToString(role.ID),
		"creator_type":  "agent",
		"creator_id":    author,
	}))
	orphanIssue, err := s.qq.GetIssue(ctx, orphan)
	if err != nil {
		t.Fatalf("load orphan issue: %v", err)
	}
	if _, err := s.svc.EnqueueTaskForIssueWithHandoff(ctx, orphanIssue, "", pgtype.UUID{}); err == nil {
		t.Fatal("an agent actor with no resolvable originator must not run a Role")
	}
}

// M-597 G2, the other half: WillEnqueueRun is what the write path and the
// preview report, so it must reach the same verdict the enqueue would. A Role
// assignee is only runnable for a human the Role's own access rules admit.
func TestIssueRunTriggerDeclinesRoleWithoutAuthorizedRequester(t *testing.T) {
	s := tier423Fixture(t)
	s.svc.FeatureFlags = roleFlagService(true, s.wsID)
	ctx := context.Background()
	rt := s.runtime(t, "m597 trigger rt")
	s.tier(t, "m597-trigger-tier", 0, rt, []string{"engineer"}, false, i32(60))
	role := roleForPilotNoTiers(t, s, "m597 trigger role", "engineer")

	outsider := s.fx.User(t, "m597 outsider", fmt.Sprintf("m597-outsider-%d@multica.test", time.Now().UnixNano()))
	s.fx.Member(t, s.wsID, outsider, "member")

	issueID := util.MustParseUUID(s.fx.Issue(t, "m597 trigger issue", testutil.Cols{
		"assignee_type": "agent",
		"assignee_id":   util.UUIDToString(role.ID),
	}))
	issue, err := s.qq.GetIssue(ctx, issueID)
	if err != nil {
		t.Fatalf("load issue: %v", err)
	}
	svc := &IssueService{Queries: s.qq, TxStarter: s.pool, TaskService: s.svc}
	in := IssueTriggerInput{Issue: issue, IsCreate: true, AssigneeChanged: true}

	for _, tc := range []struct {
		name      string
		requester pgtype.UUID
		want      bool
		reason    dispatch.ReasonCode
	}{
		{name: "the Role owner's originator queues", requester: util.MustParseUUID(s.fx.UserID), want: true},
		{name: "no originator is declined", reason: dispatch.ReasonInvocationNotAllowed},
		{name: "a member without access is declined", requester: util.MustParseUUID(outsider), reason: dispatch.ReasonInvocationNotAllowed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			trigger, ok := svc.WillEnqueueRun(ctx, in, IssueTriggerProbe{RoleRequester: tc.requester})
			if ok != tc.want {
				t.Fatalf("will enqueue = %v, want %v (decline %q)", ok, tc.want, trigger.DeclineReason)
			}
			if tc.want {
				if util.UUIDToString(trigger.AgentID) != util.UUIDToString(role.ID) {
					t.Fatalf("trigger agent = %s, want the Role", util.UUIDToString(trigger.AgentID))
				}
				return
			}
			if trigger.DeclineReason != tc.reason {
				t.Fatalf("decline = %q, want %q", trigger.DeclineReason, tc.reason)
			}
		})
	}
}

// shareRole sets a Role to public_to with one invocation target.
func shareRole(t *testing.T, s *tier423Setup, role db.Agent, targetType, targetID string) db.Agent {
	t.Helper()
	ctx := context.Background()
	if _, err := s.pool.Exec(ctx, `UPDATE agent SET permission_mode='public_to' WHERE id=$1`, role.ID); err != nil {
		t.Fatalf("share role: %v", err)
	}
	if _, err := s.pool.Exec(ctx, `INSERT INTO agent_invocation_target (agent_id, target_type, target_id) VALUES ($1, $2, $3)`, role.ID, targetType, targetID); err != nil {
		t.Fatalf("add target: %v", err)
	}
	shared, err := s.qq.GetAgent(ctx, role.ID)
	if err != nil {
		t.Fatalf("reload role: %v", err)
	}
	return shared
}

// M-1247: the Role gate is the same verdict a regular Agent gets. No originator
// (the invalid requester) is admitted only by a workspace target.
func TestAuthorizeRoleForRunMatchesAgentInvocation(t *testing.T) {
	s := tier423Fixture(t)
	s.svc.FeatureFlags = roleFlagService(true, s.wsID)
	ctx := context.Background()

	member := func(name, role string) string {
		id := s.fx.User(t, name, fmt.Sprintf("m1247-%s-%d@multica.test", name, time.Now().UnixNano()))
		if role != "" {
			s.fx.Member(t, s.wsID, id, role)
		}
		return id
	}
	plain, listed := member("plain", "member"), member("listed", "member")
	guest, admin, departed := member("guest", "guest"), member("admin", "admin"), member("departed", "")

	private := roleForPilotNoTiers(t, s, "m1247 private", "engineer")
	workspace := shareRole(t, s, roleForPilotNoTiers(t, s, "m1247 workspace", "engineer"), "workspace", s.wsID)
	scoped := shareRole(t, s, roleForPilotNoTiers(t, s, "m1247 scoped", "engineer"), "member", listed)

	for _, tc := range []struct {
		name                       string
		requester                  string
		private, workspace, scoped bool
	}{
		{name: "no originator", workspace: true},
		{name: "role owner", requester: s.fx.UserID, private: true, workspace: true, scoped: true},
		{name: "workspace admin", requester: admin, private: true, workspace: true, scoped: true},
		{name: "plain member", requester: plain, workspace: true},
		{name: "listed member", requester: listed, workspace: true, scoped: true},
		{name: "guest", requester: guest},
		{name: "departed member", requester: departed},
	} {
		var requester pgtype.UUID
		if tc.requester != "" {
			requester = util.MustParseUUID(tc.requester)
		}
		for _, role := range []struct {
			agent db.Agent
			want  bool
		}{{private, tc.private}, {workspace, tc.workspace}, {scoped, tc.scoped}} {
			err := s.svc.authorizeRoleForRun(ctx, role.agent, role.agent.WorkspaceID, requester)
			if (err == nil) != role.want {
				t.Errorf("%s on %s: err = %v, want allowed=%v", tc.name, role.agent.Name, err, role.want)
			}
		}
	}
}

// M-1247: an unattributed pick gains nothing beyond the Role itself. A
// manual-only tier is neither auto-picked nor accepted as an explicit pick.
func TestUnattributedRolePickStaysOffManualOnlyTiers(t *testing.T) {
	s := tier423Fixture(t)
	s.svc.FeatureFlags = roleFlagService(true, s.wsID)
	ctx := context.Background()
	rt := s.runtime(t, "m1247 manual rt")
	manual := s.tier(t, "m1247-manual-tier", 0, rt, []string{"engineer"}, true, i32(60))
	role := shareRole(t, s, roleForPilotNoTiers(t, s, "m1247 manual role", "engineer"), "workspace", s.wsID)

	res, _, queuedOnly, err := s.svc.applyRoleTierResolution(ctx, role, role.WorkspaceID, pgtype.UUID{}, nil, TierTriggerOverride{})
	if err != nil || !queuedOnly || res.tierID.Valid {
		t.Fatalf("auto pick = tier %s queuedOnly=%v err=%v, want a parked row with no tier", util.UUIDToString(res.tierID), queuedOnly, err)
	}
	if _, _, _, err := s.svc.applyRoleTierResolution(ctx, role, role.WorkspaceID, pgtype.UUID{}, nil, TierTriggerOverride{TierID: manual.ID}); !errors.Is(err, errUnknownTier) {
		t.Fatalf("explicit manual-only pick err = %v, want errUnknownTier", err)
	}
}

// M-1247: WillEnqueueRun and the restamp of a parked row reach the same verdict
// as the enqueue for a run with no originator.
func TestUnattributedRoleTriggerAndRestamp(t *testing.T) {
	s := tier423Fixture(t)
	s.svc.FeatureFlags = roleFlagService(true, s.wsID)
	ctx := context.Background()
	rt := s.runtime(t, "m1247 restamp rt")
	tier := s.tier(t, "m1247-restamp-tier", 0, rt, []string{"engineer"}, false, i32(60))
	role := shareRole(t, s, roleForPilotNoTiers(t, s, "m1247 restamp role", "engineer"), "workspace", s.wsID)

	author := s.fx.Agent(t, "m1247 author", "")
	issue, err := s.qq.GetIssue(ctx, util.MustParseUUID(s.fx.Issue(t, "m1247 restamp issue", testutil.Cols{
		"assignee_type": "agent",
		"assignee_id":   util.UUIDToString(role.ID),
		"creator_type":  "agent",
		"creator_id":    author,
	})))
	if err != nil {
		t.Fatalf("load issue: %v", err)
	}

	issues := &IssueService{Queries: s.qq, TxStarter: s.pool, TaskService: s.svc}
	in := IssueTriggerInput{Issue: issue, IsCreate: true, AssigneeChanged: true}
	if trigger, ok := issues.WillEnqueueRun(ctx, in, IssueTriggerProbe{}); !ok {
		t.Fatalf("will enqueue declined: %q", trigger.DeclineReason)
	}

	// Park the run (no claimable runtime), then free the tier and restamp.
	if _, err := s.pool.Exec(ctx, `UPDATE agent_runtime SET status='offline' WHERE id=$1`, rt); err != nil {
		t.Fatalf("offline runtime: %v", err)
	}
	task, err := s.svc.EnqueueTaskForIssueWithHandoff(ctx, issue, "", pgtype.UUID{})
	if err != nil {
		t.Fatalf("enqueue unattributed: %v", err)
	}
	if task.OriginatorUserID.Valid || task.RuntimeID.Valid {
		t.Fatalf("want a parked row with no originator, got originator=%v runtime=%v", task.OriginatorUserID.Valid, task.RuntimeID.Valid)
	}
	if _, err := s.pool.Exec(ctx, `UPDATE agent_runtime SET status='online' WHERE id=$1`, rt); err != nil {
		t.Fatalf("online runtime: %v", err)
	}
	stamped, ok := s.svc.restampQueuedTierTask(ctx, task)
	if !ok || util.UUIDToString(stamped.TierID) != util.UUIDToString(tier.ID) || !stamped.RuntimeID.Valid {
		t.Fatalf("restamp ok=%v tier=%s", ok, util.UUIDToString(stamped.TierID))
	}
	if stamped.OriginatorUserID.Valid {
		t.Fatal("restamp must not add an originator")
	}
}
