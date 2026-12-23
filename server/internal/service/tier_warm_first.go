package service

// M-1066: the single warm-session-first gate for issue turns.
//
// Auto-tier picks a route for a *fresh* session. Once a turn on this issue
// still has a resumable session, that session is the conversation: it is
// reused before any cold stickiness or fresh cost ladder, regardless of the
// fresh quality floor, min_difficulty or auto_pick eligibility, and it is
// pinned (not spilled) while its cache is still useful. This file is the one
// seam both the agent and role paths call; it replaces the three divergent
// warm checks that used to sit inside boundTierResolution,
// warmAffinityResolution and roleThreadTierResolution.

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// warmFirstResolution tries the conversation's healthy warm session before
// the cold ladder. warmTiers carries the tiers this turn may reuse: the
// enabled auto list, which intentionally still includes tiers gated out of
// the *fresh* ladder by min_difficulty. A bound tier is admitted too, even
// when it is not auto-pickable for this role, because reusing it is not a new
// pick. Manual-only tiers remain Owner-gated by boundManualOnlyAuthorized.
//
// ok=false means the daemon would start fresh: the caller runs the ordinary
// bound-identity check and then the fresh Auto ladder.
func (s *TaskService) warmFirstResolution(
	ctx context.Context,
	agent db.Agent,
	issueID pgtype.UUID,
	override TierTriggerOverride,
	warmTiers []db.ModelTier,
	membersByTier map[string][]db.ModelTierMember,
	runtimes map[string]db.AgentRuntime,
) (tierResolution, bool) {
	return s.warmFirstForConversation(ctx, agent,
		tierConversationScope{issueID: issueID}, override, warmTiers, membersByTier, runtimes)
}

// warmFirstForConversation is the one warm-session-first gate for both issue
// and chat turns (M-1066 + M-1067). Chat has no issue binding or thread, so it
// resolves from the conversation's chat session; everything else — the shared
// checkWarmSource gate, manual-only owner guard, busy-member wait and failover
// opt-out — is identical.
func (s *TaskService) warmFirstForConversation(
	ctx context.Context,
	agent db.Agent,
	scope tierConversationScope,
	override TierTriggerOverride,
	warmTiers []db.ModelTier,
	membersByTier map[string][]db.ModelTierMember,
	runtimes map[string]db.AgentRuntime,
) (tierResolution, bool) {
	var none tierResolution
	if s == nil || s.Queries == nil ||
		(!scope.issueID.Valid && !scope.chatSessionID.Valid) ||
		override.ignoresWarmSession() || override.TierID.Valid || len(warmTiers) == 0 {
		return none, false
	}
	if scope.chatSessionID.Valid {
		return s.chatWarmAffinityResolution(ctx, agent,
			chatWarmAffinityScope{chatSessionID: scope.chatSessionID}, override,
			warmTiers, membersByTier, runtimes, !override.DisallowWarmWait)
	}
	issueID := scope.issueID

	// A tier already selected by an explicit pick is handled before the auto
	// path; here only the Owner gate decides whether a manual-only warm
	// session may be spent.
	allowManualOnly := s.boundManualOnlyAuthorized(ctx, agent.WorkspaceID, override)
	// The issue's bound tier is the conversation's identity: when more than
	// one tier still holds a warm session, prefer its session before the
	// others even if another tier's session is newer.
	var bound *db.ModelTier
	if binding, err := s.Queries.GetIssueRoleTierBinding(ctx, db.GetIssueRoleTierBindingParams{
		IssueID: issueID, AgentID: agent.ID,
	}); err == nil && binding.TierID.Valid {
		full, ferr := s.Queries.GetModelTierInWorkspace(ctx, db.GetModelTierInWorkspaceParams{
			ID: binding.TierID, WorkspaceID: agent.WorkspaceID,
		})
		if ferr == nil && full.Enabled && (!full.ManualOnly || allowManualOnly) {
			bound = &full
		}
	}
	tiers := make([]db.ModelTier, 0, len(warmTiers)+1)
	if bound != nil {
		tiers = append(tiers, *bound)
	}
	for _, t := range warmTiers {
		if bound != nil && util.UUIDToString(t.ID) == util.UUIDToString(bound.ID) {
			continue
		}
		tiers = append(tiers, t)
	}
	members, rtByID := s.withMissingTierMembers(ctx, tiers, membersByTier, runtimes)

	// M-1079: failover exclusions also bind the warm path — a warm session
	// on an excluded member must never be reused inside the chain. (The
	// caller normally sets SkipWarmAffinity for failovers, which bails
	// above; this guards any other carrier of the exclusion sets.)
	tiers, members = filterExcludedTierMembers(override, tiers, members)
	if len(tiers) == 0 {
		return none, false
	}

	// allowWait=true: a busy warm member pins the turn instead of dropping
	// the cache to a cold tier. required=0: no fresh quality floor here.
	return s.warmAffinityResolution(ctx, agent, issueID, override.ThreadCommentID,
		override.SkipWarmAffinity, allowManualOnly, tiers, members, rtByID, !override.DisallowWarmWait)
}

// withMissingTierMembers returns copies of the caller's member and runtime maps
// that also cover every tier in tiers. Callers batch members only for the fresh
// ladder, so a tier gated out of it (min_difficulty) or admitted only as the
// conversation's own tier has none loaded, and its warm session would look
// unroutable.
func (s *TaskService) withMissingTierMembers(
	ctx context.Context,
	tiers []db.ModelTier,
	membersByTier map[string][]db.ModelTierMember,
	runtimes map[string]db.AgentRuntime,
) (map[string][]db.ModelTierMember, map[string]db.AgentRuntime) {
	members := make(map[string][]db.ModelTierMember, len(membersByTier)+1)
	for id, ms := range membersByTier {
		members[id] = ms
	}
	rtByID := make(map[string]db.AgentRuntime, len(runtimes)+1)
	for id, rt := range runtimes {
		rtByID[id] = rt
	}
	var missing []db.ModelTier
	for _, t := range tiers {
		if _, ok := members[util.UUIDToString(t.ID)]; !ok {
			missing = append(missing, t)
		}
	}
	if len(missing) > 0 {
		extraMembers, extraRuntimes := s.batchTierMembersAndRuntimes(ctx, missing)
		for id, ms := range extraMembers {
			members[id] = ms
		}
		for id, rt := range extraRuntimes {
			rtByID[id] = rt
		}
	}
	return members, rtByID
}

// tierHasWarmSession reports whether this issue still has a resumable session
// on tier. The callers use it to keep a quality/min_difficulty gate from
// evicting an already-open conversation: those gates are for fresh picks.
func (s *TaskService) tierHasWarmSession(
	ctx context.Context,
	agent db.Agent,
	tier db.ModelTier,
	issueID, triggerCommentID pgtype.UUID,
) bool {
	if s == nil || s.Queries == nil || !issueID.Valid || !tier.Enabled {
		return false
	}
	membersByTier, runtimes := s.batchTierMembersAndRuntimes(ctx, []db.ModelTier{tier})
	keys := warmLookupKeysFor([]db.ModelTier{tier}, membersByTier)
	sources, root := s.collectWarmSources(ctx, agent, issueID, triggerCommentID, keys)
	eligibleByID := map[string]db.ModelTier{util.UUIDToString(tier.ID): tier}
	now := time.Now()
	for _, src := range sources {
		// An in-flight task with no provider session has no cache to keep;
		// only a real session is exempt from the fresh-pick gates.
		if src.sessionID == "" || util.UUIDToString(src.tierID) != util.UUIDToString(tier.ID) {
			continue
		}
		if _, ok := s.checkWarmSource(ctx, agent, src, root, eligibleByID,
			membersByTier, runtimes, tier.ManualOnly, false, now); ok {
			return true
		}
	}
	return false
}
