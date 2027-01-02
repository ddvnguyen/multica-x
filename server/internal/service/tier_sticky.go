package service

// M-958: sticky (issue, agent) -> (tier, member) identity and the
// cache-preserving warm-resume queue.
//
// Once auto-tier has picked a tier for a Role on an issue, every later turn on
// that (issue, agent) reuses it. Only an explicit pick or an unhealthy/quietly
// unavailable bound tier may change it. A warm session on a full member stays
// pinned until its cache window closes instead of dropping to a cold tier.

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// boundTierResolution honours an existing issue_role_tier_binding ahead of the
// normal cost ladder. ok=false means "no usable binding": the caller runs the
// ladder unchanged. Explicit picks (@Role#tier, picker, preset) never reach
// here — they are resolved and stamped before the auto path — and failover
// replacements opt out via SkipWarmAffinity.
func (s *TaskService) boundTierResolution(
	ctx context.Context,
	agent db.Agent,
	issueID pgtype.UUID,
	override TierTriggerOverride,
	eligible []db.ModelTier,
	membersByTier map[string][]db.ModelTierMember,
	runtimes map[string]db.AgentRuntime,
	required int,
	now time.Time,
	difficulty int,
	minDiffOf func(db.ModelTier) int,
	memberOf func(db.ModelTier) bool,
) (tierResolution, bool) {
	var none tierResolution
	if !issueID.Valid || override.SkipWarmAffinity || override.TierID.Valid {
		return none, false
	}
	binding, err := s.Queries.GetIssueRoleTierBinding(ctx, db.GetIssueRoleTierBindingParams{
		IssueID: issueID, AgentID: agent.ID,
	})
	if err != nil {
		return none, false // no rows (or a transient read error): use the ladder
	}
	if !binding.TierID.Valid {
		return none, false
	}
	// M-1292: a card-excluded tier or member is not re-admitted by the sticky
	// binding; the ladder picks a different tier instead.
	if override.excludesTierMember(binding.TierID, binding.TierMemberID) {
		return none, false
	}

	var tier *db.ModelTier
	coldNotMember := false
	for i := range eligible {
		if util.UUIDToString(eligible[i].ID) == util.UUIDToString(binding.TierID) {
			tier = &eligible[i]
			break
		}
	}
	if tier == nil {
		// The bound tier can be absent from the auto list because it is
		// manual-only, not auto-pickable for this role, or gated by
		// min_difficulty. M-1066: none of those exclude a live warm session;
		// a manual-only tier still needs an Owner trigger (M-798).
		// A tier no longer selected for the agent or Role stays re-admittable
		// for warmth only; a cold turn must rebind.
		full, ferr := s.Queries.GetModelTierInWorkspace(ctx, db.GetModelTierInWorkspaceParams{
			ID: binding.TierID, WorkspaceID: agent.WorkspaceID,
		})
		if ferr != nil || !full.Enabled {
			return none, false
		}
		if full.ManualOnly && !s.boundManualOnlyAuthorized(ctx, agent.WorkspaceID, override) {
			return none, false
		}
		coldNotMember = memberOf != nil && !memberOf(full)
		extraMembers, extraRuntimes := s.batchTierMembersAndRuntimes(ctx, []db.ModelTier{full})
		for id, rt := range extraRuntimes {
			runtimes[id] = rt
		}
		membersByTier[util.UUIDToString(full.ID)] = extraMembers[util.UUIDToString(full.ID)]
		tier = &full
	}

	// Prefer the bound member; fall back to any healthy member of the tier
	// when it was disabled, cooled down, repointed or removed.
	var member *db.ModelTierMember
	var runtime db.AgentRuntime
	members := membersByTier[util.UUIDToString(tier.ID)]
	if binding.TierMemberID.Valid {
		for i := range members {
			if util.UUIDToString(members[i].ID) == util.UUIDToString(binding.TierMemberID) {
				if m, rt, ok := healthyBoundMember(members[i], runtimes, now); ok {
					member, runtime = &m, rt
				}
				break
			}
		}
	}
	if member == nil {
		for i := range members {
			if override.excludesTierMember(tier.ID, members[i].ID) {
				continue
			}
			if m, rt, ok := healthyBoundMember(members[i], runtimes, now); ok {
				member, runtime = &m, rt
				break
			}
		}
	}
	if member == nil {
		// Legacy tier with no member rows: the tier itself carries the route.
		// A tier that has members but whose every member is unhealthy must
		// not borrow the tier-level route — it would pin the issue to a
		// cooling member's runtime (M-1066).
		if len(members) > 0 {
			return none, false
		}
		if !tier.RuntimeID.Valid || tierCoolingDown(tier.CooldownUntil, now) {
			return none, false
		}
		if required > 0 && tierEffectiveQuality(*tier) < required &&
			(override.ignoresWarmSession() || !s.tierHasWarmSession(ctx, agent, *tier, issueID, override.ThreadCommentID)) {
			return none, false
		}
		rt, ok := runtimes[util.UUIDToString(tier.RuntimeID)]
		if !ok || !isRuntimeClaimable(rt) {
			return none, false
		}
		return s.boundLegacyResolution(ctx, agent, *tier, rt, issueID, override.ThreadCommentID, override.ignoresWarmSession(), now)
	}
	// Is the daemon going to resume a session on this member? The same
	// sources and gate as M-935 affinity decide warmth; a failed tier source
	// never pins a stale cache.
	warm := false
	var warmSrc warmAffinitySource
	var warmRoot string
	// A turn that starts a fresh session keeps its tier but is never warm.
	if !override.ignoresWarmSession() {
		keys := []warmLookupKey{{runtimeID: runtime.ID, model: member.Model}}
		sourceList, root := s.collectWarmSources(ctx, agent, issueID, override.ThreadCommentID, keys)
		for _, src := range sourceList {
			if util.UUIDToString(src.tierID) != util.UUIDToString(tier.ID) {
				continue
			}
			if src.memberID.Valid && util.UUIDToString(src.memberID) != util.UUIDToString(member.ID) {
				continue
			}
			if warmAffinityTierFailure(src.failureReason) {
				continue
			}
			if !s.warmSessionGate(agent, runtime, member.Model, tier, src, root) {
				continue
			}
			warm, warmSrc, warmRoot = true, src, root
			break
		}
	}
	var wait pgtype.Timestamptz
	if warm {
		wait = s.warmWaitUntilFor(agent, runtime, warmSrc, warmRoot, now)
	}
	// M-1066: the quality/min_difficulty gates below are for *fresh* picks.
	// A healthy warm session keeps its tier, even when unrated or below the
	// current issue's floor.
	if !warm {
		if coldNotMember {
			return none, false
		}
		if required > 0 && tierEffectiveQuality(*tier) < required {
			return none, false
		}
		if minDiffOf != nil && minDiffOf(*tier) > difficulty {
			return none, false
		}
	}

	free, err := MemberFreeSlotsForKind(ctx, s.FeatureFlags, s.Queries, *member, hourQuotaAdjustedRuntime(tier.CostModel, member.ProviderSlots, runtime), warm)
	if err != nil {
		return none, false
	}
	if free <= 0 && !warm {
		// M-955: the bound member is cold and full, but the tier (the agent
		// identity) may have a healthy sibling with a free slot. Keep the
		// tier before releasing the identity to the ladder.
		for i := range members {
			if util.UUIDToString(members[i].ID) == util.UUIDToString(member.ID) {
				continue
			}
			m, rt, ok := healthyBoundMember(members[i], runtimes, now)
			if !ok {
				continue
			}
			sibFree, ferr := MemberFreeSlotsForKind(ctx, s.FeatureFlags, s.Queries, m, hourQuotaAdjustedRuntime(tier.CostModel, m.ProviderSlots, rt), false)
			if ferr != nil || sibFree <= 0 {
				continue
			}
			return tierResolutionForMember(tierMemberAvailability{
				tier: *tier, member: m, runtime: rt,
			}, false, !tier.Quality.Valid), true
		}
		// A fresh (or cache-cold) turn must not queue behind a full member:
		// another tier/member may be free, and Owner decision 01a26e08 says
		// auto picks never wait behind a busy tier. A quota-out bound tier
		// releases its identity here and is rebound by the ladder.
		return none, false
	}
	if free <= 0 && override.DisallowWarmWait {
		// M-1066 B4: re-resolving an expired warm wait must not re-pin a
		// still-busy member for another park window. Fall through to a free
		// tier instead of issuing a fresh warm_wait_until here.
		return none, false
	}
	res := tierResolutionForMember(tierMemberAvailability{
		tier: *tier, member: *member, runtime: runtime,
	}, false, !tier.Quality.Valid)
	if !warm || !wait.Valid {
		return res, true
	}
	res.isWarmResume = true
	res.warmWaitUntil = wait
	if free <= 0 && !wait.Time.After(now.Add(30*time.Second)) {
		return none, false // too little cache left to justify pinning
	}
	// A warm member with no free slot keeps the task pinned until its cache
	// window closes; the claim fence takes it as soon as a slot opens.
	return res, true
}

func (s *TaskService) boundLegacyResolution(
	ctx context.Context, agent db.Agent, tier db.ModelTier, rt db.AgentRuntime,
	issueID pgtype.UUID, triggerCommentID pgtype.UUID, ignoreWarm bool, now time.Time,
) (tierResolution, bool) {
	warm := false
	var warmSrc warmAffinitySource
	var warmRoot string
	if !ignoreWarm {
		keys := []warmLookupKey{{runtimeID: rt.ID, model: tier.Model}}
		sources, root := s.collectWarmSources(ctx, agent, issueID, triggerCommentID, keys)
		for _, src := range sources {
			if util.UUIDToString(src.tierID) != util.UUIDToString(tier.ID) {
				continue
			}
			if warmAffinityTierFailure(src.failureReason) || !s.warmSessionGate(agent, rt, tier.Model, &tier, src, root) {
				continue
			}
			warm, warmSrc, warmRoot = true, src, root
			break
		}
	}
	free, err := LegacyTierFreeSlots(ctx, s.FeatureFlags, s.Queries, tier, hourQuotaAdjustedRuntime(tier.CostModel, tier.ProviderSlots, rt))
	if err != nil {
		return tierResolution{}, false
	}
	if free <= 0 && !warm {
		return tierResolution{}, false
	}
	res := tierResolutionFor(tierAvailability{tier: tier, runtime: rt}, false, !tier.Quality.Valid)
	if !warm {
		return res, true
	}
	wait := s.warmWaitUntilFor(agent, rt, warmSrc, warmRoot, now)
	if !wait.Valid {
		return tierResolution{}, false
	}
	res.isWarmResume = true
	res.warmWaitUntil = wait
	return res, true
}

// healthyBoundMember applies the same health gates the affinity and ladder
// paths use. A failing member is skipped, but it never cools or disables the
// binding here — the caller falls through to the ladder and a successful
// stamp there rebinds the identity.
func healthyBoundMember(member db.ModelTierMember, runtimes map[string]db.AgentRuntime, now time.Time) (db.ModelTierMember, db.AgentRuntime, bool) {
	if !member.Enabled || tierCoolingDown(member.CooldownUntil, now) || !member.RuntimeID.Valid {
		return member, db.AgentRuntime{}, false
	}
	rt, ok := runtimes[util.UUIDToString(member.RuntimeID)]
	if !ok || !isRuntimeClaimable(rt) {
		return member, db.AgentRuntime{}, false
	}
	return member, rt, true
}

// boundManualOnlyAuthorized preserves M-779/M-798: a manual-only tier bound
// by an Owner's explicit pick is only reused when another Owner-triggered
// turn (or the Owner-authored waking comment in the same thread) spends it.
func (s *TaskService) boundManualOnlyAuthorized(ctx context.Context, workspaceID pgtype.UUID, override TierTriggerOverride) bool {
	if override.ThreadAuthorID.Valid && s.isWorkspaceOwner(ctx, workspaceID, override.ThreadAuthorID) {
		return true
	}
	if override.Requester.Valid && s.isWorkspaceOwner(ctx, workspaceID, override.Requester) {
		return true
	}
	return false
}

// stampTierBinding upserts the identity for a stamped task. Called only after
// the queue row was written, so a coalesced enqueue never leaves a binding
// without a corresponding run. An explicit @Role#tier pick always rebinds.
// M-1066: a transient capacity/cooldown/fallback spill must not clobber a
// healthy prior binding — only a first bind, a failover replacement or an
// unusable prior tier may replace it.
func (s *TaskService) stampTierBinding(ctx context.Context, task db.AgentTaskQueue, override TierTriggerOverride) {
	if !task.IssueID.Valid || !task.TierID.Valid || !task.AgentID.Valid {
		return
	}
	if !(task.TierExplicit || override.TierID.Valid) {
		prior, err := s.Queries.GetIssueRoleTierBinding(ctx, db.GetIssueRoleTierBindingParams{
			IssueID: task.IssueID, AgentID: task.AgentID,
		})
		failover := override.SkipWarmAffinity || isFailoverReplacementTask(task)
		if err == nil && prior.TierID.Valid &&
			(prior.BoundBy == "explicit" || !failover) &&
			s.boundTierStillUsable(ctx, task.AgentID, prior) {
			return
		}
	}
	boundBy := "auto"
	if task.TierExplicit || override.TierID.Valid {
		boundBy = "explicit"
	}
	if _, err := s.Queries.UpsertIssueRoleTierBinding(ctx, db.UpsertIssueRoleTierBindingParams{
		IssueID:      task.IssueID,
		AgentID:      task.AgentID,
		TierID:       task.TierID,
		TierMemberID: task.TierMemberID,
		BoundBy:      boundBy,
	}); err != nil && !errors.Is(err, pgx.ErrNoRows) {
		// A binding is a cache optimisation: a failed write must never fail
		// the enqueue it decorates.
		logTierPark("upsert issue role tier binding", err)
	}
}

// boundTierStillUsable reports whether the prior binding still names a
// live route: an enabled, non-cooling tier and member on a claimable runtime.
// A stale binding is replaced by the next successful stamp instead of
// pinning the issue to a tier that can no longer run it.
func (s *TaskService) boundTierStillUsable(ctx context.Context, agentID pgtype.UUID, binding db.IssueRoleTierBinding) bool {
	if !binding.TierID.Valid || s == nil || s.Queries == nil {
		return false
	}
	agent, err := s.Queries.GetAgent(ctx, agentID)
	if err != nil {
		return false
	}
	tier, err := s.Queries.GetModelTierInWorkspace(ctx, db.GetModelTierInWorkspaceParams{
		ID: binding.TierID, WorkspaceID: agent.WorkspaceID,
	})
	if err != nil || !tier.Enabled || tierCoolingDown(tier.CooldownUntil, time.Now()) {
		return false
	}
	if !s.boundTierStillMember(ctx, agent, binding) {
		return false
	}
	if !binding.TierMemberID.Valid {
		return true
	}
	member, err := s.Queries.GetModelTierMember(ctx, binding.TierMemberID)
	if err != nil || !member.Enabled || tierCoolingDown(member.CooldownUntil, time.Now()) || !member.RuntimeID.Valid {
		return false
	}
	rt, err := s.Queries.GetAgentRuntime(ctx, member.RuntimeID)
	if err != nil || !isRuntimeClaimable(rt) {
		return false
	}
	return true
}

// boundTierStillMember checks that the bound tier is still selectable for
// this agent: an agent_tier selection, or a row in the Role's role-keyed
// list. auto_pick=false rows and Owner-gated manual_only tiers count as
// membership — they were valid bindings, just not fresh auto picks.
func (s *TaskService) boundTierStillMember(ctx context.Context, agent db.Agent, binding db.IssueRoleTierBinding) bool {
	if !binding.TierID.Valid {
		return false
	}
	tierID := util.UUIDToString(binding.TierID)
	if roleRunEnabled(ctx, s, agent) {
		roleKey := normalizeTierRole(agent.TierRole.String)
		rows, err := s.Queries.ListModelTierRolesByWorkspace(ctx, agent.WorkspaceID)
		if err != nil {
			return false
		}
		for _, row := range rows {
			if row.Role == roleKey && util.UUIDToString(row.TierID) == tierID {
				return true
			}
		}
		return false
	}
	ids, err := s.Queries.ListAgentTierIDs(ctx, agent.ID)
	if err != nil {
		return false
	}
	for _, id := range ids {
		if util.UUIDToString(id) == tierID {
			return true
		}
	}
	return false
}
