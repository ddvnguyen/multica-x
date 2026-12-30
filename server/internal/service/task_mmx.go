package service

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/featureflags"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// TierTriggerOverride, role-thread tier preference, and MMX tier resolution
// (M-965, S3 seam extraction). Moved out of task.go so the upstream file
// carries only the minimal mount hooks. Behavior is unchanged.

type TierTriggerOverride struct {
	TierID        pgtype.UUID
	PresetID      pgtype.UUID
	PresetAgentID pgtype.UUID
	RuntimeID     pgtype.UUID
	Model         string
	Requester     pgtype.UUID

	// M-1067: the conversation a chat turn continues. A chat task has no
	// issue_id, so the tier resolver needs the chat session to find the warm
	// session the conversation already owns. This is trigger context, not a
	// pick: IsZero deliberately ignores it and an explicit tier still wins.
	ChatSessionID pgtype.UUID

	// M-662 soft thread-tier preference. These fields are deliberately NOT
	// considered by IsZero: a reused thread tier must never be stamped
	// tier_explicit or take the explicit pick's park-without-fallback path.
	// ThreadCommentID is the comment that woke the Role; the resolver walks
	// that comment's thread to find the preferred tier. ThreadAuthorID is the
	// comment author's user id only when the author is a member — an agent
	// author must not spend a manual-only tier a second time.
	ThreadCommentID pgtype.UUID
	ThreadAuthorID  pgtype.UUID

	// SkipEnqueueDedup opts a replacement out of the M-989 120s rapid
	// duplicate coalescing gate. Failover replacements set it so a replacement
	// is never coalesced back into the run it is replacing.
	SkipEnqueueDedup bool

	// M-935 warm-session affinity opt-out. Failover replacements set it so
	// the replacement goes through the cost ladder instead of sticking to
	// the just-failed member. Like the thread fields, it never counts for
	// IsZero and never stamps tier_explicit.
	SkipWarmAffinity bool

	// FreshSession marks a turn that starts a new provider session (a context
	// reset or a fresh rerun). Such a turn resumes nothing, so it must not be
	// pinned to, or wait for, a warm member. Unlike SkipWarmAffinity it is not
	// a failover: the issue keeps its bound tier and binding. It never counts
	// for IsZero and never stamps tier_explicit.
	FreshSession bool

	// M-1066 B4: when re-resolving an expired warm wait, disallow re-pinning
	// to a busy member so the task moves to a free tier instead of
	// re-pinning the same busy member for another park window.
	DisallowWarmWait bool

	// M-1079: failover exclusion sets. A failover hop names the member that
	// just failed (ExcludeMemberIDs), or — for a legacy memberless run —
	// the whole tier (ExcludeTierIDs). Resolvers must never re-pick an
	// excluded member/tier within the chain. This replaces the old
	// implicit exclusion via the failed member's cooldown, which local
	// tiers no longer arm. Like the thread fields, exclusions never count
	// for IsZero and never stamp tier_explicit.
	ExcludeTierIDs   map[string]bool
	ExcludeMemberIDs map[string]bool

	// M-1089 1a: failover replacements continue an already-admitted turn, so
	// they bypass ErrIssueHasBlockers (stage-blocked issues) while still
	// enforcing ErrIssueInTriage.
	SkipBlockerGuard bool

	// M-1089 1b: inherited context bytes for agent-targeted (mention) enqueues,
	// e.g. failover chains. Carried into CreateAgentTask.ExtraContext.
	ExtraContext []byte
}

// ignoresWarmSession reports whether this turn must not reuse a warm session:
// a failover replacement, or a turn that starts a fresh one.
func (o TierTriggerOverride) ignoresWarmSession() bool {
	return o.SkipWarmAffinity || o.FreshSession
}

// startsFreshSession reports whether an enqueue really starts a new session.
// A plain rerun also carries force_fresh_session, as a signal for older claim
// handlers, but it resumes its exact source session; only a fresh rerun, or a
// forced turn with no rerun source, discards continuity.
func startsFreshSession(forceFreshSession bool, rerunOfTaskID pgtype.UUID, freshRerun bool) bool {
	return freshRerun || (forceFreshSession && !rerunOfTaskID.Valid)
}

// taskStartsFreshSession is startsFreshSession for a row already queued, used
// when a parked or stale row resolves its tier again.
func taskStartsFreshSession(task db.AgentTaskQueue) bool {
	return startsFreshSession(task.ForceFreshSession, task.RerunOfTaskID, IsFreshRerun(task))
}

// withTurnContext carries what warm-session reuse needs to know about the turn:
// the waking comment (M-935 thread filter) and whether it starts fresh. Neither
// counts for IsZero, so explicit picks are unaffected.
func (o TierTriggerOverride) withTurnContext(triggerCommentID pgtype.UUID, fresh bool) TierTriggerOverride {
	if !o.ThreadCommentID.Valid && triggerCommentID.Valid {
		o.ThreadCommentID = triggerCommentID
	}
	o.FreshSession = fresh
	return o
}

// queuedTierOverride carries a parked row's conversation back into the resolver:
// its chat session, which has no issue to look up, and whether it starts fresh.
func queuedTierOverride(task db.AgentTaskQueue) TierTriggerOverride {
	o := TierTriggerOverride{FreshSession: taskStartsFreshSession(task)}
	if !task.IssueID.Valid {
		o.ChatSessionID = task.ChatSessionID
	}
	return o
}

func (o TierTriggerOverride) IsZero() bool {
	return !o.TierID.Valid && !o.PresetID.Valid && !o.RuntimeID.Valid && o.Model == ""
}

// excludesTierMember reports whether (tierID, memberID) is excluded from a
// failover resolution (M-1079): the tier is in the tier-level set, or the
// member is in the member-level set. A memberless candidate (memberID
// invalid) can only be excluded at the tier level.
func (o TierTriggerOverride) excludesTierMember(tierID, memberID pgtype.UUID) bool {
	if tierID.Valid && o.ExcludeTierIDs[util.UUIDToString(tierID)] {
		return true
	}
	if memberID.Valid && o.ExcludeMemberIDs[util.UUIDToString(memberID)] {
		return true
	}
	return false
}

// filterExcludedTierMembers drops excluded tiers/members from a resolver
// candidate set (M-1079). A tier left with no members because every member
// was excluded is dropped entirely — leaving it in the list would let the
// memberless legacy path in tierMemberCapacity re-pick it. A genuinely
// memberless legacy tier is dropped only by the tier-level set.
func filterExcludedTierMembers(override TierTriggerOverride, tiers []db.ModelTier, membersByTier map[string][]db.ModelTierMember) ([]db.ModelTier, map[string][]db.ModelTierMember) {
	if len(override.ExcludeTierIDs) == 0 && len(override.ExcludeMemberIDs) == 0 {
		return tiers, membersByTier
	}
	outTiers := make([]db.ModelTier, 0, len(tiers))
	outMembers := make(map[string][]db.ModelTierMember, len(membersByTier))
	for _, t := range tiers {
		tid := util.UUIDToString(t.ID)
		if override.ExcludeTierIDs[tid] {
			continue
		}
		members, batched := membersByTier[tid]
		if batched && len(members) > 0 {
			// Copy-on-filter: never mutate the caller's slice in place.
			var kept []db.ModelTierMember
			for _, m := range members {
				if override.ExcludeMemberIDs[util.UUIDToString(m.ID)] {
					continue
				}
				kept = append(kept, m)
			}
			if len(kept) == 0 {
				continue
			}
			outMembers[tid] = kept
		} else if batched {
			outMembers[tid] = members
		}
		outTiers = append(outTiers, t)
	}
	return outTiers, outMembers
}

// withRoleThreadTierPreference arms the M-662 soft tier preference for a Role
// woken by a comment with no explicit tier or preset. Every other trigger —
// plain Agents, top-level/assignee wakes without a comment, preset picks,
// runtime overrides and explicit @Role#tier — is left untouched.
func (s *TaskService) withRoleThreadTierPreference(ctx context.Context, agent db.Agent, triggerCommentID pgtype.UUID, override TierTriggerOverride) TierTriggerOverride {
	if !roleRunEnabled(ctx, s, agent) || !override.IsZero() || !triggerCommentID.Valid {
		return override
	}
	override.ThreadCommentID = triggerCommentID
	comment, err := s.Queries.GetComment(ctx, triggerCommentID)
	if err == nil && comment.AuthorType == "member" {
		override.ThreadAuthorID = comment.AuthorID
	}
	return override
}

// tierConversationScope is the conversation a turn continues. Exactly one of
// IssueID / ChatSessionID is valid: an issue turn keeps its difficulty, sticky
// binding and thread preference; a chat turn has no issue, so the same
// warm-first resolver looks the session up by chat_session_id instead. This is
// the single seam both paths share — chat does not get its own ladder.
type tierConversationScope struct {
	issueID       pgtype.UUID
	chatSessionID pgtype.UUID
}

func conversationScope(issueID pgtype.UUID, override TierTriggerOverride) tierConversationScope {
	if override.ChatSessionID.Valid {
		return tierConversationScope{chatSessionID: override.ChatSessionID}
	}
	return tierConversationScope{issueID: issueID}
}

// tierExplicitFlag marks the M-359 run record: the stamp came from a
// sender's explicit pick (override set and a tier actually stamped), not
// the idx-ranked resolver. One-off runtime overrides stamp no tier, so
// they stay unmarked.
func tierExplicitFlag(tierID pgtype.UUID, override TierTriggerOverride) pgtype.Bool {
	if tierID.Valid && !override.IsZero() {
		return pgtype.Bool{Bool: true, Valid: true}
	}
	return pgtype.Bool{}
}

func (s *TaskService) applyTierResolution(ctx context.Context, agent db.Agent) (tierResolution, pgtype.Bool, bool, error) {
	return s.applyTierResolutionWithOverride(ctx, agent, pgtype.UUID{}, nil, TierTriggerOverride{}, pgtype.UUID{})
}

// applyTierResolutionWithOverride is applyTierResolution plus the M-359
// explicit pick, M-423 role/quality aware. TierID selects one tier without
// ranking (owner-gated for manual-only via override.Requester); RuntimeID+
// Model stamps a one-off override that is still blocked when it targets a
// manual-only tier's runtime for a non-owner. issueID/properties carry the
// task issue for difficulty-aware auto-resolve; zero values mean legacy
// behavior (levels default to 1). requester is the picking member, threaded
// separately because a plain (non-explicit) Role pick still authorizes the
// Role against the member who performed it. An override.ChatSessionID turns
// this into a chat-scoped resolution; the same ladder and warm-first gate run
// with the chat session as the conversation instead of the issue.
func (s *TaskService) applyTierResolutionWithOverride(ctx context.Context, agent db.Agent, issueID pgtype.UUID, properties []byte, override TierTriggerOverride, requester pgtype.UUID) (res tierResolution, parked pgtype.Bool, queuedOnly bool, err error) {
	var none tierResolution
	scope := conversationScope(issueID, override)
	// M-965 (S3): when the mmx_tiers module is off, fall back to upstream
	// dispatch — no tier resolution, no tier stamp, agent's own runtime/model.
	// Checked before the Role path so a Role also skips tier resolution while
	// the module is off. With a valid runtime we return the upstream dispatch
	// shape (runtimeID set, hasCapacity true); without one we error cleanly
	// instead of inserting a NULL-runtime row.
	if !featureflags.MmxTiersEnabled(ctx, s.FeatureFlags) {
		if agent.RuntimeID.Valid {
			return tierResolution{runtimeID: agent.RuntimeID, hasCapacity: true}, pgtype.Bool{}, false, nil
		}
		return none, pgtype.Bool{}, false, errUnknownTier
	}
	// M-1292: card-level exclusions for this agent (after two failures on a
	// tier). Soft: merged into ExcludeTierIDs, never a TierID pick. Every
	// issue-scoped resolution goes through here, so wakeups, handoffs and
	// ask/plan enqueues honor it too.
	override = s.withCardTierExclusions(ctx, agent, issueID, override)
	// M-499 slice 2: a Role is a model-free identity. Its tiers come from the
	// role-keyed M-497 index, not from agent_tier, and it is authorized on every
	// pick (including retry). Everything else keeps the Agent path below —
	// including a Role-shaped row seen while the flag is off (M-501 spike).
	if roleRunEnabled(ctx, s, agent) {
		roleOverride := override
		if !roleOverride.Requester.Valid {
			roleOverride.Requester = requester
		}
		return s.applyRoleTierResolutionForConversation(ctx, agent, agent.WorkspaceID, scope, properties, roleOverride)
	}
	if override.RuntimeID.Valid {
		// One-off runtime+model override: allowed unless it targets a
		// manual-only tier's runtime for a non-owner — the equivalent-tier
		// rule, so a raw override cannot bypass manual-only protection.
		if s.runtimeGuardedByManualOnlyTier(ctx, agent.WorkspaceID, override.RuntimeID) &&
			!s.isWorkspaceOwner(ctx, agent.WorkspaceID, override.Requester) {
			return none, pgtype.Bool{}, false, errUnknownTier
		}
		var modelText pgtype.Text
		if override.Model != "" {
			modelText = pgtype.Text{String: override.Model, Valid: true}
		}
		return tierResolution{runtimeID: override.RuntimeID, modelOverride: modelText, hasCapacity: true}, pgtype.Bool{}, false, nil
	}
	if override.TierID.Valid {
		if override.PresetID.Valid && (!override.PresetAgentID.Valid || util.UUIDToString(override.PresetAgentID) != util.UUIDToString(agent.ID)) {
			return none, pgtype.Bool{}, false, errUnknownTier
		}
		r, rerr := s.resolveExplicitTierByIDAs(ctx, agent, override.TierID, override.Requester, issueID, override.ThreadCommentID, override.ignoresWarmSession())
		if rerr == nil {
			return r, pgtype.Bool{}, false, nil
		}
		if override.PresetID.Valid {
			// Manual-only authorization is never bypassed by preset fallback.
			if !errors.Is(rerr, errUnknownTier) && !errors.Is(rerr, errNoExplicitTierCapacity) {
				return none, pgtype.Bool{}, false, rerr
			}
			if tier, terr := s.Queries.GetModelTierInWorkspace(ctx, db.GetModelTierInWorkspaceParams{ID: override.TierID, WorkspaceID: agent.WorkspaceID}); terr == nil {
				if tier.Enabled && tier.ManualOnly && !s.isWorkspaceOwner(ctx, agent.WorkspaceID, override.Requester) {
					return none, pgtype.Bool{}, false, errUnknownTier
				}
			} else if !errors.Is(terr, pgx.ErrNoRows) {
				return none, pgtype.Bool{}, false, terr
			}
			if !agent.UseTiers {
				none.presetFallbackReason = presetTierFallbackReason(rerr)
				return none, pgtype.Bool{Bool: true, Valid: true}, true, nil
			}
			fallback, ferr := s.resolveAgentTierForConversation(ctx, agent, scope, properties, override)
			if ferr == nil {
				fallback.presetFallbackReason = presetTierFallbackReason(rerr)
				return fallback, pgtype.Bool{}, false, nil
			}
			if errors.Is(ferr, errNoTierCapacity) {
				none.presetFallbackReason = presetTierFallbackReason(rerr)
				return none, pgtype.Bool{Bool: true, Valid: true}, true, nil
			}
			return none, pgtype.Bool{}, false, ferr
		}
		if errors.Is(rerr, errNoExplicitTierCapacity) {
			// Parked with the tier stamped: queued, visible, no fallback.
			tier, terr := s.Queries.GetModelTierInWorkspace(ctx, db.GetModelTierInWorkspaceParams{
				ID:          override.TierID,
				WorkspaceID: agent.WorkspaceID,
			})
			if terr != nil {
				return none, pgtype.Bool{}, false, terr
			}
			return tierResolution{
				modelOverride:     pgtype.Text{String: tier.Model, Valid: tier.Model != ""},
				thinkingLevel:     tierTextOrNull(tier.ThinkingLevel),
				serviceTier:       tierTextOrNull(tier.ServiceTier),
				tierID:            tier.ID,
				qualityUnverified: !tier.Quality.Valid,
			}, pgtype.Bool{Bool: true, Valid: true}, true, nil
		}
		return none, pgtype.Bool{}, false, rerr
	}

	if !agent.UseTiers {
		return tierResolution{runtimeID: agent.RuntimeID, hasCapacity: true}, pgtype.Bool{}, false, nil
	}
	r, rerr := s.resolveAgentTierForConversation(ctx, agent, scope, properties, override)
	if rerr == nil {
		return r, pgtype.Bool{}, false, nil
	}
	if errors.Is(rerr, errNoTierCapacity) {
		return none, pgtype.Bool{Bool: true, Valid: true}, true, nil
	}
	return none, pgtype.Bool{}, false, rerr
}

func presetTierFallbackReason(err error) string {
	if errors.Is(err, errNoExplicitTierCapacity) {
		return "tier_no_capacity"
	}
	return "tier_unavailable"
}

// runtimeGuardedByManualOnlyTier reports whether any enabled manual-only tier
// in the workspace binds the given runtime. A one-off runtime override onto
// such a runtime is the functional equivalent of picking that tier, so the
// owner gate applies to the override too.
func (s *TaskService) runtimeGuardedByManualOnlyTier(ctx context.Context, workspaceID, runtimeID pgtype.UUID) bool {
	tiers, err := s.Queries.ListModelTiers(ctx, workspaceID)
	if err != nil {
		return false
	}
	for _, t := range tiers {
		if t.Enabled && t.ManualOnly && t.RuntimeID.Valid &&
			util.UUIDToString(t.RuntimeID) == util.UUIDToString(runtimeID) {
			return true
		}
	}
	return false
}
