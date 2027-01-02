package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/attribution"
	"github.com/multica-ai/multica/server/internal/chattitle"
	"github.com/multica-ai/multica/server/internal/events"
	"github.com/multica-ai/multica/server/internal/featureflags"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/dbid"
	"github.com/multica-ai/multica/server/pkg/protocol"
	"github.com/multica-ai/multica/server/pkg/taskfailure"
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

func (s *TaskService) enqueueIssueTaskWithCommentPlanAndOverride(ctx context.Context, issue db.Issue, triggerCommentID pgtype.UUID, coalescedCommentIDs []pgtype.UUID, forceFreshSession bool, handoffNote string, actorUserID pgtype.UUID, rerunOfTaskID pgtype.UUID, fireAt pgtype.Timestamptz, origin RunOrigin, freshRerun bool, wasCorrected bool, override TierTriggerOverride, extraContext []byte, workflowHandoff bool, acceptedComment *db.CommentDeliveryObligation) (db.AgentTaskQueue, error) {
	if !issue.AssigneeID.Valid {
		slog.Error("task enqueue failed", "issue_id", util.UUIDToString(issue.ID), "error", "issue has no assignee")
		return db.AgentTaskQueue{}, fmt.Errorf("issue has no assignee")
	}
	if err := guardIssueNotInTriageSkipBlockers(ctx, s.Queries, issue.ID, origin, override.SkipBlockerGuard); err != nil {
		return db.AgentTaskQueue{}, err
	}

	agent, err := s.Queries.GetAgent(ctx, issue.AssigneeID)
	if err != nil {
		slog.Error("task enqueue failed", "issue_id", util.UUIDToString(issue.ID), "error", err)
		return db.AgentTaskQueue{}, fmt.Errorf("load agent: %w", err)
	}
	if agent.ArchivedAt.Valid {
		slog.Debug("task enqueue skipped: agent is archived", "issue_id", util.UUIDToString(issue.ID), "agent_id", util.UUIDToString(agent.ID))
		return db.AgentTaskQueue{}, ErrAgentArchived
	}
	// A Role has no runtime of its own (M-501): its tier stamp supplies one at
	// applyTierResolutionWithOverride below, so it must pass this legacy guard.
	if !agent.RuntimeID.Valid && !agent.UseTiers && !roleRunEnabled(ctx, s, agent) {
		slog.Error("task enqueue failed", "issue_id", util.UUIDToString(issue.ID), "error", "agent has no runtime")
		return db.AgentTaskQueue{}, ErrAgentNoRuntime
	}

	// The issue assignee reacting to an agent-authored comment is a
	// comment_source attribution (a special case of delegation); a member
	// comment or direct member assignment is direct_human. attr.UserID is the
	// same value the pre-MUL-4302 resolver produced, so overlay/authorization
	// are unchanged; the extra fields are audit provenance.
	var attr attribution.Result
	if acceptedComment == nil {
		attr = s.attributionForIssueTask(ctx, issue, triggerCommentID, attribution.SourceCommentSource, actorUserID)
	} else {
		attr, err = s.attributionForAcceptedComment(ctx, *acceptedComment, attribution.SourceCommentSource)
		if err != nil {
			return db.AgentTaskQueue{}, err
		}
	}
	// M-597: capture the human originator before the fallback. An agent actor
	// hands down no member id, so a Role pick is authorized against this human;
	// owner_fallback fills in an accountable human for audit only and must not
	// become an authorization grant.
	rolePickOriginator := attr.UserID
	// No precise human resolved → owner_fallback (accountable = agent owner), or
	// refuse the enqueue if the workspace is fail-closed (MUL-4302 §3.5).
	attr, err = s.applyAttributionFallback(ctx, attr, agent)
	if err != nil {
		slog.Warn("task enqueue refused: attribution fail-closed", "issue_id", util.UUIDToString(issue.ID), "agent_id", util.UUIDToString(issue.AssigneeID))
		return db.AgentTaskQueue{}, err
	}
	if err := s.guardRunProjectAccess(ctx, issue, agent, attr.UserID, attr.AccountableUserID); err != nil {
		return db.AgentTaskQueue{}, err
	}
	var headSha pgtype.Text
	if acceptedComment != nil {
		headSha, err = commentDeliveryReviewHead(ctx, s.Queries, issue.ID)
		if err != nil {
			return db.AgentTaskQueue{}, err
		}
	} else {
		headSha = s.ResolveIssueReviewSHAParam(ctx, issue.ID)
	}
	originatorUserID := attr.UserID
	runtimeMCPOverlay, err := s.buildRuntimeMCPOverlay(ctx, originatorUserID, agent)
	if err != nil {
		return db.AgentTaskQueue{}, err
	}
	if s.coalesceRapidDuplicateIssueEnqueue(ctx, issue, agent, triggerCommentID, rerunOfTaskID, freshRerun, fireAt, attr, override) {
		return db.AgentTaskQueue{}, ErrDuplicatePendingTask
	}
	// M-351: a use_tiers agent resolves its runtime + model stamp from the
	// first selected tier with a free provider slot. Full tiers are
	// backpressure: the row is still inserted (queued) but carries no
	// runtime, so no daemon can claim it until promotion re-resolves. A Role
	// pick is authorized against the human the actor acts for (M-597).
	tierRequester := actorUserID
	if roleRunEnabled(ctx, s, agent) {
		tierRequester = rolePickRequester(actorUserID, rolePickOriginator)
	}
	override = s.withRoleThreadTierPreference(ctx, agent, triggerCommentID, override)
	override = override.withTurnContext(triggerCommentID, startsFreshSession(forceFreshSession, rerunOfTaskID, freshRerun))
	tierRes, tierParked, tierQueuedOnly, tierErr := s.applyTierResolutionWithOverride(ctx, agent, issue.ID, issue.Properties, override, tierRequester)
	tierExplicit := tierExplicitFlag(tierRes.tierID, override)
	if tierErr != nil {
		return db.AgentTaskQueue{}, tierErr
	}
	quotaDefer := s.checkQuotaWall(ctx, issue.WorkspaceID, issue.AssigneeID, issue.ID, tierRes.runtimeID, attr.HumanAction)
	if quotaDefer.existing {
		return db.AgentTaskQueue{}, ErrDuplicatePendingTask
	}
	attrSource, attrDelegatedFrom, attrEvidenceKind, attrEvidenceRef := attributionCreateParams(ctx, attr)
	inheritedSquadID := s.resolveInheritedSquadID(ctx, issue, issue.AssigneeID, pgtype.UUID{}, attrDelegatedFrom)
	if !wasCorrected && rerunOfTaskID.Valid && !freshRerun {
		wasCorrected = true
	}
	if !wasCorrected && triggerCommentID.Valid && s.commentWasCorrection(ctx, issue, triggerCommentID) {
		wasCorrected = true
	}
	createParams := db.CreateAgentTaskParams{
		ID:                    dbid.NewV7(),
		AgentID:               issue.AssigneeID,
		RuntimeID:             tierRes.runtimeID,
		ModelOverride:         tierRes.modelOverride,
		ThinkingLevelOverride: tierRes.thinkingLevel,
		ServiceTierOverride:   tierRes.serviceTier,
		TierID:                tierRes.tierID,
		TierMemberID:          tierRes.memberID,
		TierParked:            tierParked,
		TierExplicit:          tierExplicit,
		TierQualityFallback:   pgtype.Bool{Bool: tierRes.qualityFallback, Valid: tierRes.qualityFallback},
		TierQualityUnverified: pgtype.Bool{Bool: tierRes.qualityUnverified, Valid: tierRes.qualityUnverified},
		IsWarmResume:          pgtype.Bool{Bool: tierRes.isWarmResume, Valid: tierRes.isWarmResume},
		WarmWaitUntil:         tierRes.warmWaitUntil,
		RequestedPresetID:     override.PresetID,
		RequestedTierID:       override.TierID,
		PresetFallbackReason:  pgtype.Text{String: tierRes.presetFallbackReason, Valid: tierRes.presetFallbackReason != ""},
		IssueID:               issue.ID,
		Priority:              priorityToInt(issue.Priority),
		UsageSquadID:          inheritedSquadID,
		TriggerCommentID:      triggerCommentID,
		CoalescedCommentIds:   coalescedCommentIDs,
		TriggerSummary:        s.buildCommentTriggerSummary(ctx, issue.WorkspaceID, triggerCommentID),
		ForceFreshSession:     pgtype.Bool{Bool: forceFreshSession, Valid: forceFreshSession},
		HandoffNote:           pgtype.Text{String: handoffNote, Valid: handoffNote != ""},
		OriginatorUserID:      originatorUserID,
		AccountableUserID:     attr.AccountableUserID,
		RuleVersionID:         attr.RuleVersionID,
		RerunOfTaskID:         rerunOfTaskID,
		FreshRerun:            pgtype.Bool{Bool: freshRerun, Valid: true},
		WasCorrected:          pgtype.Bool{Bool: wasCorrected, Valid: wasCorrected},
		RuntimeMcpOverlay:     runtimeMCPOverlay.Overlay,
		RuntimeConnectedApps:  runtimeMCPOverlay.ConnectedApps,
		OriginatorSource:      attrSource,
		DelegatedFromTaskID:   attrDelegatedFrom,
		TriggerEvidenceKind:   attrEvidenceKind,
		TriggerEvidenceRefID:  attrEvidenceRef,
		// Stamp the reviewed head so dedup can distinguish this run's target
		// from a later request against a new HEAD (TEN-356).
		HeadSha: headSha,
		// extraContext is written in the same INSERT as the row: a failover's
		// inherited wakeup facts must be readable by the first claim, which can
		// arrive immediately after the enqueue's daemon wakeup.
		ExtraContext: extraContext,
	}
	if err := applyIssueEnqueueDeferralsMMX(issue, agent.ID, attr.HumanAction, &fireAt, quotaDefer, &createParams); err != nil {
		return db.AgentTaskQueue{}, err
	}
	if workflowHandoff {
		task, reused, err := s.createDirectWorkflowHandoffTask(ctx, issue, createParams)
		if err != nil {
			if errors.Is(err, ErrDuplicatePendingTask) {
				return db.AgentTaskQueue{}, ErrDuplicatePendingTask
			}
			slog.Error("workflow handoff enqueue failed", "issue_id", util.UUIDToString(issue.ID), "error", err)
			return db.AgentTaskQueue{}, fmt.Errorf("create task: %w", err)
		}
		if reused {
			slog.Info("workflow handoff covered by a queued run",
				"task_id", util.UUIDToString(task.ID),
				"issue_id", util.UUIDToString(issue.ID),
				"agent_id", util.UUIDToString(issue.AssigneeID),
			)
			return task, ErrDuplicatePendingTask
		}
		slog.Info("workflow handoff task enqueued",
			"task_id", util.UUIDToString(task.ID),
			"issue_id", util.UUIDToString(issue.ID),
			"agent_id", util.UUIDToString(issue.AssigneeID),
		)
		s.RecordHumanDelegation(ctx, attr)
		s.publishDeferredWorkflowHandoff(ctx, task)
		return task, nil
	}
	var task db.AgentTaskQueue
	if acceptedComment != nil {
		err = s.WithAcceptedCommentWrite(ctx, issue, agent, *acceptedComment, attr.UserID, attr.AccountableUserID, func(q *db.Queries, head pgtype.Text) error {
			createParams.HeadSha = head
			var writeErr error
			if task, writeErr = q.CreateAgentTask(ctx, createParams); writeErr != nil {
				return writeErr
			}
			return acknowledgeIssueBlockerRelease(ctx, q, origin, task.ID)
		})
	} else {
		task, err = s.createIssueTaskWithBlockerRelease(ctx, origin, func(q *db.Queries) (db.AgentTaskQueue, error) {
			if fireAt.Valid {
				return q.CreateDeferredChannelIssueTask(ctx, db.CreateDeferredChannelIssueTaskParams{
					ID:                    dbid.NewV7(),
					AgentID:               createParams.AgentID,
					RuntimeID:             createParams.RuntimeID,
					IssueID:               createParams.IssueID,
					Priority:              createParams.Priority,
					TriggerCommentID:      createParams.TriggerCommentID,
					CoalescedCommentIds:   createParams.CoalescedCommentIds,
					TriggerSummary:        createParams.TriggerSummary,
					ForceFreshSession:     createParams.ForceFreshSession,
					IsLeaderTask:          createParams.IsLeaderTask,
					HandoffNote:           createParams.HandoffNote,
					SquadID:               createParams.SquadID,
					HeadSha:               createParams.HeadSha,
					OriginatorUserID:      createParams.OriginatorUserID,
					AccountableUserID:     createParams.AccountableUserID,
					RuntimeMcpOverlay:     createParams.RuntimeMcpOverlay,
					RuntimeConnectedApps:  createParams.RuntimeConnectedApps,
					OriginatorSource:      createParams.OriginatorSource,
					DelegatedFromTaskID:   createParams.DelegatedFromTaskID,
					RuleVersionID:         createParams.RuleVersionID,
					RerunOfTaskID:         createParams.RerunOfTaskID,
					TriggerEvidenceKind:   createParams.TriggerEvidenceKind,
					TriggerEvidenceRefID:  createParams.TriggerEvidenceRefID,
					ModelOverride:         createParams.ModelOverride,
					ThinkingLevelOverride: createParams.ThinkingLevelOverride,
					ServiceTierOverride:   createParams.ServiceTierOverride,
					TierID:                createParams.TierID,
					TierMemberID:          createParams.TierMemberID,
					TierParked:            createParams.TierParked,
					TierExplicit:          createParams.TierExplicit,
					IsWarmResume:          createParams.IsWarmResume,
					WarmWaitUntil:         createParams.WarmWaitUntil,
					FireAt:                fireAt,
				})
			}
			return q.CreateAgentTask(ctx, createParams)
		})
	}
	if err != nil {
		// A concurrent enqueue for the same (issue, agent) won the race and the
		// unique index rejected this insert. That is benign — a sibling run
		// already covers this target — so log it at debug and return a typed
		// sentinel the caller maps to a coalesced outcome / 409 rather than a
		// 500 that leaks the raw constraint name (#5914). Mirrors the mention
		// path in enqueueMentionTaskWithCommentPlan.
		if isDuplicatePendingTaskErr(err) {
			slog.Debug("task enqueue coalesced: pending task already exists", "issue_id", util.UUIDToString(issue.ID), "agent_id", util.UUIDToString(issue.AssigneeID))
			return db.AgentTaskQueue{}, ErrDuplicatePendingTask
		}
		slog.Error("task enqueue failed", "issue_id", util.UUIDToString(issue.ID), "error", err)
		return db.AgentTaskQueue{}, fmt.Errorf("create task: %w", err)
	}
	// M-958: bind the identity only once the row exists. A warm-resume wait
	// keeps the same (tier, member) on the next turn of this issue.
	s.stampTierBinding(ctx, task, override)

	slog.Info("task enqueued",
		"task_id", util.UUIDToString(task.ID),
		"issue_id", util.UUIDToString(issue.ID),
		"agent_id", util.UUIDToString(issue.AssigneeID),
		"force_fresh_session", forceFreshSession,
	)
	s.RecordHumanDelegation(ctx, attr)
	if fireAt.Valid {
		return task, nil
	}
	if tierQueuedOnly {
		// M-351: no tier had capacity, so the row carries no runtime. Log and
		// broadcast queued, but wake no daemon: promotion on the next capacity
		// change re-resolves and stamps it then.
		slog.Info("task enqueued without capacity: waiting for a tier slot",
			"task_id", util.UUIDToString(task.ID),
			"issue_id", util.UUIDToString(issue.ID),
			"agent_id", util.UUIDToString(issue.AssigneeID),
		)
		s.broadcastTaskEvent(ctx, protocol.EventTaskQueued, task)
		return task, nil
	}
	// Order matters: broadcast first, notify daemon second. notifyTaskAvailable
	// kicks an in-process channel that the daemon picks up over HTTP and
	// claims; the claim path then emits its own task:dispatch. Doing the
	// queued broadcast afterwards risks the dispatch event reaching clients
	// before the queued one (rare but unsafe-by-construction). Publishing
	// in the desired observe-order makes correctness independent of timing.
	s.broadcastTaskEvent(ctx, protocol.EventTaskQueued, task)
	s.NotifyTaskEnqueued(ctx, task)
	return task, nil
}

func (s *TaskService) enqueueMentionTaskWithCommentPlanAndOverride(ctx context.Context, issue db.Issue, agentID pgtype.UUID, triggerCommentID pgtype.UUID, coalescedCommentIDs []pgtype.UUID, isLeader bool, squadID pgtype.UUID, forceFreshSession bool, handoffNote string, actorUserID pgtype.UUID, rerunOfTaskID pgtype.UUID, origin RunOrigin, freshRerun, workflowHandoff bool, wasCorrected bool, override TierTriggerOverride, acceptedComment *db.CommentDeliveryObligation) (db.AgentTaskQueue, error) {
	if err := guardIssueNotInTriageSkipBlockers(ctx, s.Queries, issue.ID, origin, override.SkipBlockerGuard); err != nil {
		return db.AgentTaskQueue{}, err
	}
	agent, err := s.Queries.GetAgent(ctx, agentID)
	if err != nil {
		slog.Error("mention task enqueue failed: agent not found", "issue_id", util.UUIDToString(issue.ID), "agent_id", util.UUIDToString(agentID), "error", err)
		return db.AgentTaskQueue{}, fmt.Errorf("load agent: %w", err)
	}
	if agent.ArchivedAt.Valid {
		slog.Debug("mention task enqueue skipped: agent is archived", "issue_id", util.UUIDToString(issue.ID), "agent_id", util.UUIDToString(agentID))
		return db.AgentTaskQueue{}, ErrAgentArchived
	}
	if !agent.RuntimeID.Valid && !agent.UseTiers && !roleRunEnabled(ctx, s, agent) {
		slog.Error("mention task enqueue failed: agent has no runtime", "issue_id", util.UUIDToString(issue.ID), "agent_id", util.UUIDToString(agentID))
		return db.AgentTaskQueue{}, ErrAgentNoRuntime
	}

	// An explicit mention / thread-parent / squad-leader hop from an
	// agent-authored comment is a delegation (the parent task's human is
	// copied); a member mention is direct_human. attr.UserID matches the
	// pre-MUL-4302 value, so authorization is unchanged.
	var attr attribution.Result
	if acceptedComment == nil {
		attr = s.attributionForIssueTask(ctx, issue, triggerCommentID, attribution.SourceDelegation, actorUserID)
	} else {
		attr, err = s.attributionForAcceptedComment(ctx, *acceptedComment, attribution.SourceDelegation)
		if err != nil {
			return db.AgentTaskQueue{}, err
		}
	}
	// M-597: the human a Role pick is authorized against, captured before the
	// audit-only owner_fallback can fill it in.
	rolePickOriginator := attr.UserID
	// No precise human resolved → owner_fallback (accountable = agent owner), or
	// refuse the enqueue if the workspace is fail-closed (MUL-4302 §3.5).
	attr, err = s.applyAttributionFallback(ctx, attr, agent)
	if err != nil {
		slog.Warn("mention task enqueue refused: attribution fail-closed", "issue_id", util.UUIDToString(issue.ID), "agent_id", util.UUIDToString(agentID))
		return db.AgentTaskQueue{}, err
	}
	if err := s.guardRunProjectAccess(ctx, issue, agent, attr.UserID, attr.AccountableUserID); err != nil {
		return db.AgentTaskQueue{}, err
	}
	var headSha pgtype.Text
	if acceptedComment != nil {
		headSha, err = commentDeliveryReviewHead(ctx, s.Queries, issue.ID)
		if err != nil {
			return db.AgentTaskQueue{}, err
		}
	} else {
		headSha = s.ResolveIssueReviewSHAParam(ctx, issue.ID)
	}
	originatorUserID := attr.UserID
	runtimeMCPOverlay, err := s.buildRuntimeMCPOverlay(ctx, originatorUserID, agent)
	if err != nil {
		return db.AgentTaskQueue{}, err
	}
	tierRequester := actorUserID
	if roleRunEnabled(ctx, s, agent) {
		tierRequester = rolePickRequester(actorUserID, rolePickOriginator)
	}
	override = s.withRoleThreadTierPreference(ctx, agent, triggerCommentID, override)
	override = override.withTurnContext(triggerCommentID, startsFreshSession(forceFreshSession, rerunOfTaskID, freshRerun))
	tierRes, tierParked, tierQueuedOnly, tierErr := s.applyTierResolutionWithOverride(ctx, agent, issue.ID, issue.Properties, override, tierRequester)
	tierExplicit := tierExplicitFlag(tierRes.tierID, override)
	if tierErr != nil {
		return db.AgentTaskQueue{}, tierErr
	}
	quotaDefer := s.checkQuotaWall(ctx, issue.WorkspaceID, agentID, issue.ID, tierRes.runtimeID, attr.HumanAction)
	if quotaDefer.existing {
		return db.AgentTaskQueue{}, ErrDuplicatePendingTask
	}
	attrSource, attrDelegatedFrom, attrEvidenceKind, attrEvidenceRef := attributionCreateParams(ctx, attr)
	resolvedSquadID := s.resolveInheritedSquadID(ctx, issue, agentID, squadID, attrDelegatedFrom)
	if !wasCorrected && rerunOfTaskID.Valid && !freshRerun {
		wasCorrected = true
	}
	if !wasCorrected && triggerCommentID.Valid && s.commentWasCorrection(ctx, issue, triggerCommentID) {
		wasCorrected = true
	}
	params := db.CreateAgentTaskParams{
		ID:                    dbid.NewV7(),
		AgentID:               agentID,
		RuntimeID:             tierRes.runtimeID,
		ModelOverride:         tierRes.modelOverride,
		ThinkingLevelOverride: tierRes.thinkingLevel,
		ServiceTierOverride:   tierRes.serviceTier,
		TierID:                tierRes.tierID,
		TierMemberID:          tierRes.memberID,
		TierParked:            tierParked,
		TierExplicit:          tierExplicit,
		TierQualityFallback:   pgtype.Bool{Bool: tierRes.qualityFallback, Valid: tierRes.qualityFallback},
		TierQualityUnverified: pgtype.Bool{Bool: tierRes.qualityUnverified, Valid: tierRes.qualityUnverified},
		IsWarmResume:          pgtype.Bool{Bool: tierRes.isWarmResume, Valid: tierRes.isWarmResume},
		WarmWaitUntil:         tierRes.warmWaitUntil,
		IssueID:               issue.ID,
		Priority:              priorityToInt(issue.Priority),
		TriggerCommentID:      triggerCommentID,
		CoalescedCommentIds:   coalescedCommentIDs,
		TriggerSummary:        s.buildCommentTriggerSummary(ctx, issue.WorkspaceID, triggerCommentID),
		IsLeaderTask:          pgtype.Bool{Bool: isLeader, Valid: isLeader},
		ForceFreshSession:     pgtype.Bool{Bool: forceFreshSession, Valid: forceFreshSession},
		HandoffNote:           pgtype.Text{String: handoffNote, Valid: handoffNote != ""},
		ExtraContext:          override.ExtraContext,
		SquadID:               squadID,
		UsageSquadID:          resolvedSquadID,
		OriginatorUserID:      originatorUserID,
		AccountableUserID:     attr.AccountableUserID,
		RuleVersionID:         attr.RuleVersionID,
		RerunOfTaskID:         rerunOfTaskID,
		FreshRerun:            pgtype.Bool{Bool: freshRerun, Valid: true},
		WasCorrected:          pgtype.Bool{Bool: wasCorrected, Valid: wasCorrected},
		RuntimeMcpOverlay:     runtimeMCPOverlay.Overlay,
		RuntimeConnectedApps:  runtimeMCPOverlay.ConnectedApps,
		OriginatorSource:      attrSource,
		DelegatedFromTaskID:   attrDelegatedFrom,
		TriggerEvidenceKind:   attrEvidenceKind,
		TriggerEvidenceRefID:  attrEvidenceRef,
		// Stamp the reviewed head so dedup can distinguish this run's target
		// from a later request against a new HEAD (TEN-356).
		HeadSha: headSha,
	}
	if err := applyMentionEnqueueDeferralsMMX(issue, agentID, attr.HumanAction, workflowHandoff, quotaDefer, &params); err != nil {
		return db.AgentTaskQueue{}, err
	}
	var task db.AgentTaskQueue
	if acceptedComment != nil {
		err = s.WithAcceptedCommentWrite(ctx, issue, agent, *acceptedComment, attr.UserID, attr.AccountableUserID, func(q *db.Queries, head pgtype.Text) error {
			params.HeadSha = head
			var writeErr error
			if task, writeErr = q.CreateAgentTask(ctx, params); writeErr != nil {
				return writeErr
			}
			return acknowledgeIssueBlockerRelease(ctx, q, origin, task.ID)
		})
	} else if workflowHandoff {
		task, err = s.createWorkflowSquadHandoffTask(ctx, issue, params)
	} else {
		// Ordinary admission consumes a pending blocker release in the same
		// transaction as the insert, so the dependency rule cannot dispatch
		// this run a second time.
		task, err = s.createIssueTaskWithBlockerRelease(ctx, origin, func(q *db.Queries) (db.AgentTaskQueue, error) {
			return q.CreateAgentTask(ctx, params)
		})
	}
	if err != nil {
		// A concurrent enqueue for the same (issue, agent) won the race and the
		// unique index rejected this insert. That is benign — a sibling run
		// already covers this target — so log it at debug and return a typed
		// sentinel the caller maps to a coalesced outcome / 409 rather than a
		// 500 that leaks the raw constraint name (#5914).
		if errors.Is(err, ErrDuplicatePendingTask) || isDuplicatePendingTaskErr(err) {
			slog.Debug("mention task enqueue coalesced: pending task already exists", "issue_id", util.UUIDToString(issue.ID), "agent_id", util.UUIDToString(agentID))
			return db.AgentTaskQueue{}, ErrDuplicatePendingTask
		}
		slog.Error("mention task enqueue failed", "issue_id", util.UUIDToString(issue.ID), "agent_id", util.UUIDToString(agentID), "error", err)
		return db.AgentTaskQueue{}, fmt.Errorf("create task: %w", err)
	}
	// M-958: record the resolved identity only for a real enqueued row.
	s.stampTierBinding(ctx, task, override)

	slog.Info("mention task enqueued", "task_id", util.UUIDToString(task.ID), "issue_id", util.UUIDToString(issue.ID), "agent_id", util.UUIDToString(agentID), "is_leader_task", isLeader)
	s.RecordHumanDelegation(ctx, attr)
	if tierQueuedOnly && !workflowHandoff {
		// M-351: see enqueueIssueTaskWithCommentPlan — queued without a
		// stamped runtime; promotion re-resolves when a slot frees.
		s.broadcastTaskEvent(ctx, protocol.EventTaskQueued, task)
		return task, nil
	}
	if workflowHandoff {
		s.publishDeferredWorkflowHandoff(ctx, task)
		return task, nil
	}
	// See EnqueueTaskForIssue for ordering rationale.
	s.broadcastTaskEvent(ctx, protocol.EventTaskQueued, task)
	s.NotifyTaskEnqueued(ctx, task)
	return task, nil
}

// enqueueQuickCreateTaskWithOverride is enqueueQuickCreateTask with an M-359
// explicit pick (tier picker or runtime+model override in quick-create).
func (s *TaskService) enqueueQuickCreateTaskWithOverride(ctx context.Context, workspaceID, requesterID pgtype.UUID, agentID, squadID pgtype.UUID, prompt, priority, dueDate string, projectID, parentIssueID pgtype.UUID, attachmentIDs []pgtype.UUID, capture *SourceContextCapture, override TierTriggerOverride) (db.AgentTaskQueue, error) {
	agent, err := s.Queries.GetAgent(ctx, agentID)
	if err != nil {
		return db.AgentTaskQueue{}, fmt.Errorf("load agent: %w", err)
	}
	if agent.ArchivedAt.Valid {
		return db.AgentTaskQueue{}, fmt.Errorf("agent is archived")
	}
	if !agent.RuntimeID.Valid && !agent.UseTiers && !roleRunEnabled(ctx, s, agent) {
		return db.AgentTaskQueue{}, fmt.Errorf("agent has no runtime")
	}

	payload := QuickCreateContext{
		Type:        QuickCreateContextType,
		Prompt:      prompt,
		RequesterID: util.UUIDToString(requesterID),
		WorkspaceID: util.UUIDToString(workspaceID),
		Priority:    priority,
		DueDate:     dueDate,
	}
	if projectID.Valid {
		payload.ProjectID = util.UUIDToString(projectID)
	}
	if squadID.Valid {
		payload.SquadID = util.UUIDToString(squadID)
	}
	if parentIssueID.Valid {
		payload.ParentIssueID = util.UUIDToString(parentIssueID)
	}
	if capture != nil {
		payload.SourceContextID = util.UUIDToString(capture.ID)
	}
	if len(attachmentIDs) > 0 {
		payload.AttachmentIDs = make([]string, 0, len(attachmentIDs))
		for _, id := range attachmentIDs {
			if id.Valid {
				payload.AttachmentIDs = append(payload.AttachmentIDs, util.UUIDToString(id))
			}
		}
	}
	contextJSON, err := json.Marshal(payload)
	if err != nil {
		return db.AgentTaskQueue{}, fmt.Errorf("marshal quick-create context: %w", err)
	}

	// The requester who submitted the quick-create modal is the direct_human
	// originator and accountable. Quick-create is the ONE enqueue path with no
	// antecedent row to point the uniform evidence pair at: the run's whole job is
	// to CREATE the issue, so at enqueue time there is no comment / issue / session
	// / run to reference (the issue is linked back later via LinkTaskToIssue).
	// Evidence is therefore intentionally NULL; the accountable human is captured on
	// originator/accountable_user_id, so this is not a NULL-source bypass — source
	// is still stamped direct_human (MUL-4302 §2).
	attr := attribution.DirectHumanRun(requesterID, "", pgtype.UUID{})
	// An unresolved requester degrades to owner_fallback (accountable = agent
	// owner), or is refused if the workspace is fail-closed (MUL-4302 §3.5).
	attr, err = s.applyAttributionFallback(ctx, attr, agent)
	if err != nil {
		return db.AgentTaskQueue{}, err
	}
	// The claim hands this run the project's description and resources (and
	// the parent issue for a sub-issue), so it is gated like an issue run.
	if err := s.guardQuickCreateProjectAccess(ctx, workspaceID, agent, requesterID, attr.AccountableUserID, projectID, parentIssueID); err != nil {
		return db.AgentTaskQueue{}, err
	}
	attrSource, _, attrEvidenceKind, attrEvidenceRef := attributionCreateParams(ctx, attr)
	runtimeMCPOverlay, err := s.buildRuntimeMCPOverlay(ctx, requesterID, agent)
	if err != nil {
		return db.AgentTaskQueue{}, err
	}
	// M-351 auto path, or the M-359 explicit pick when override is set. Chat has
	// no issue: difficulty-unaware (levels default to 1).
	// M-1067: an open chat session is the conversation — resolve it before the
	// fresh Auto ladder so every Auto turn reuses the warm chat session. A
	// tier-less agent (legacy runtime path) keeps the shared behavior.
	tierRes, tierParked, tierQueuedOnly, tierErr := s.applyTierResolutionWithOverride(ctx, agent, pgtype.UUID{}, nil, override, requesterID)
	tierExplicit := tierExplicitFlag(tierRes.tierID, override)
	if tierErr != nil {
		return db.AgentTaskQueue{}, tierErr
	}
	taskID := dbid.NewV7()
	createParams := db.CreateQuickCreateTaskParams{
		ID:                    taskID,
		AgentID:               agentID,
		RuntimeID:             tierRes.runtimeID,
		ModelOverride:         tierRes.modelOverride,
		ThinkingLevelOverride: tierRes.thinkingLevel,
		ServiceTierOverride:   tierRes.serviceTier,
		TierID:                tierRes.tierID,
		TierMemberID:          tierRes.memberID,
		TierParked:            tierParked,
		TierExplicit:          tierExplicit,
		TierQualityFallback:   pgtype.Bool{Bool: tierRes.qualityFallback, Valid: tierRes.qualityFallback},
		TierQualityUnverified: pgtype.Bool{Bool: tierRes.qualityUnverified, Valid: tierRes.qualityUnverified},
		Priority:              priorityToInt("high"),
		Context:               contextJSON,
		OriginatorUserID:      requesterID,
		AccountableUserID:     attr.AccountableUserID,
		RuntimeMcpOverlay:     runtimeMCPOverlay.Overlay,
		RuntimeConnectedApps:  runtimeMCPOverlay.ConnectedApps,
		OriginatorSource:      attrSource,
		TriggerEvidenceKind:   attrEvidenceKind,
		TriggerEvidenceRefID:  attrEvidenceRef,
	}
	var task db.AgentTaskQueue
	if capture == nil {
		task, err = s.Queries.CreateQuickCreateTask(ctx, createParams)
	} else {
		tx, beginErr := s.TxStarter.Begin(ctx)
		if beginErr != nil {
			return db.AgentTaskQueue{}, fmt.Errorf("begin quick-create source context tx: %w", beginErr)
		}
		defer tx.Rollback(ctx)
		qtx := s.Queries.WithTx(tx)
		if _, err = qtx.LockIssueForDescriptionUpdate(ctx, db.LockIssueForDescriptionUpdateParams{
			ID: capture.SourceIssueID, WorkspaceID: workspaceID,
		}); err == nil {
			var locked []pgtype.UUID
			locked, err = qtx.LockCommentAncestorPath(ctx, db.LockCommentAncestorPathParams{
				CommentID: capture.AnchorCommentID, WorkspaceID: workspaceID, IssueID: capture.SourceIssueID,
			})
			if err == nil && len(locked) == 0 {
				err = ErrAnchorCommentDeleted
			}
		}
		if errors.Is(err, pgx.ErrNoRows) {
			err = ErrSourceIssueDeleted
		}
		if err == nil {
			var current SourceContextBuild
			current, err = BuildSourceContext(ctx, qtx, workspaceID, capture.AnchorCommentID)
			if err == nil && current.Digest != capture.Digest {
				err = ErrSourceContextChanged
			}
		}
		if err == nil {
			task, err = qtx.CreateQuickCreateTask(ctx, createParams)
		}
		if err == nil {
			_, err = PersistSourceContext(ctx, qtx, *capture, pgtype.UUID{}, task.ID)
		}
		if err == nil {
			err = tx.Commit(ctx)
		}
	}
	if err != nil {
		return db.AgentTaskQueue{}, fmt.Errorf("create quick-create task with source context: %w", err)
	}

	slog.Info("quick-create task enqueued",
		"task_id", util.UUIDToString(task.ID),
		"agent_id", util.UUIDToString(agentID),
		"squad_id", payload.SquadID,
		"requester_id", util.UUIDToString(requesterID),
		"workspace_id", util.UUIDToString(workspaceID),
		"project_id", payload.ProjectID,
		"parent_issue_id", payload.ParentIssueID,
	)
	// Match every other Enqueue* path: kick the daemon WS so the task
	// gets claimed promptly instead of waiting for the next 30 s poll
	// cycle. Without this the user perceives "quick create never
	// triggered" because the modal closes immediately and the task
	// sits in 'queued' until the next sleepWithContextOrWakeup tick.
	s.RecordHumanDelegation(ctx, attr)
	if tierQueuedOnly {
		// M-351: no tier had capacity — broadcast queued, wake no daemon.
		s.broadcastTaskEvent(ctx, protocol.EventTaskQueued, task)
		return task, nil
	}
	s.NotifyTaskEnqueued(ctx, task)
	return task, nil
}

// enqueueChatTaskTxWithOverride is enqueueChatTaskTx with an M-359 explicit pick.
func (s *TaskService) enqueueChatTaskTxWithOverride(
	ctx context.Context,
	qtx *db.Queries,
	chatSession db.ChatSession,
	initiatorUserID pgtype.UUID,
	forceFreshSession bool,
	contextRevision int64,
	requireDelivery bool,
	expectedBindingID pgtype.UUID,
	expectedRouteRevision int64,
	prepared PreparedChatTaskEnqueue,
	override TierTriggerOverride,
) (db.AgentTaskQueue, error) {
	currentSession, err := qtx.LockChatSessionForEnqueue(ctx, chatSession.ID)
	if err != nil {
		return db.AgentTaskQueue{}, fmt.Errorf("lock chat session: %w", err)
	}
	if currentSession.Status != "active" {
		return db.AgentTaskQueue{}, ErrChatSessionArchived
	}

	agent, err := qtx.GetAgentForClaimUpdate(ctx, chatSession.AgentID)
	if err != nil {
		return db.AgentTaskQueue{}, fmt.Errorf("reload chat agent: %w", err)
	}
	if agent.ArchivedAt.Valid {
		return db.AgentTaskQueue{}, ErrChatTaskAgentArchived
	}
	if !agent.RuntimeID.Valid && !agent.UseTiers && !roleRunEnabled(ctx, s, agent) {
		return db.AgentTaskQueue{}, ErrChatTaskAgentNoRuntime
	}

	binding, bindingErr := qtx.LockChannelChatSessionBindingForContext(ctx, chatSession.ID)
	if bindingErr != nil && !errors.Is(bindingErr, pgx.ErrNoRows) {
		return db.AgentTaskQueue{}, fmt.Errorf("lock channel chat binding: %w", bindingErr)
	}
	if requireDelivery {
		if errors.Is(bindingErr, pgx.ErrNoRows) {
			return db.AgentTaskQueue{}, fmt.Errorf("lock channel chat binding: %w", pgx.ErrNoRows)
		}
		routeMatches := expectedBindingID.Valid &&
			binding.ID == expectedBindingID &&
			binding.RouteRevision == expectedRouteRevision
		if binding.RetiredAt.Valid && !routeMatches {
			return db.AgentTaskQueue{}, fmt.Errorf("lock retired channel chat binding: %w", pgx.ErrNoRows)
		}
		if expectedBindingID.Valid && !routeMatches {
			return db.AgentTaskQueue{}, fmt.Errorf("lock expected channel chat route: %w", pgx.ErrNoRows)
		}
	}

	pendingFresh := false
	if bindingErr == nil {
		if contextRevision <= 0 {
			contextRevision = binding.ContextRevision
		}
		generation, err := qtx.LockChannelChatContextGenerationByRevision(
			ctx, db.LockChannelChatContextGenerationByRevisionParams{
				ChatSessionID: chatSession.ID, Revision: contextRevision,
			},
		)
		if err != nil {
			return db.AgentTaskQueue{}, fmt.Errorf("lock channel context generation: %w", err)
		}
		pendingFresh = generation.PendingFresh
	}
	if pendingFresh {
		forceFreshSession = true
	}

	mediaPendingUntil, err := qtx.GetChannelMediaPendingUntil(
		ctx, db.GetChannelMediaPendingUntilParams{
			ChatSessionID: chatSession.ID,
			ChannelContextRevision: pgtype.Int8{
				Int64: contextRevision, Valid: contextRevision > 0,
			},
		},
	)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return db.AgentTaskQueue{}, fmt.Errorf("load channel media pending deadline: %w", err)
	}
	if errors.Is(err, pgx.ErrNoRows) {
		mediaPendingUntil = pgtype.Timestamptz{}
	}

	// M-351 auto path, or the M-359 explicit pick when override is set. Chat has
	// no issue: difficulty-unaware (levels default to 1).
	// M-1067: an open chat session is the conversation — resolve it before the
	// fresh Auto ladder so every Auto turn reuses the warm chat session. A
	// tier-less agent (legacy runtime path) keeps the shared behavior.
	chatOverride := override
	chatOverride.ChatSessionID = chatSession.ID
	chatOverride.FreshSession = forceFreshSession
	tierRes, tierParked, _, tierErr := s.applyTierResolutionWithOverride(ctx, agent, pgtype.UUID{}, nil, chatOverride, initiatorUserID)
	if tierErr != nil {
		return db.AgentTaskQueue{}, tierErr
	}
	tierExplicit := tierExplicitFlag(tierRes.tierID, override)
	task, err := qtx.CreateChatTask(ctx, db.CreateChatTaskParams{
		ID:                    dbid.NewV7(),
		AgentID:               chatSession.AgentID,
		RuntimeID:             tierRes.runtimeID,
		ModelOverride:         tierRes.modelOverride,
		ThinkingLevelOverride: tierRes.thinkingLevel,
		ServiceTierOverride:   tierRes.serviceTier,
		TierID:                tierRes.tierID,
		TierMemberID:          tierRes.memberID,
		TierParked:            tierParked,
		TierExplicit:          tierExplicit,
		TierQualityFallback:   pgtype.Bool{Bool: tierRes.qualityFallback, Valid: tierRes.qualityFallback},
		TierQualityUnverified: pgtype.Bool{Bool: tierRes.qualityUnverified, Valid: tierRes.qualityUnverified},
		IsWarmResume:          pgtype.Bool{Bool: tierRes.isWarmResume, Valid: tierRes.isWarmResume},
		WarmWaitUntil:         tierRes.warmWaitUntil,
		Priority:              2,
		ChatSessionID:         chatSession.ID,
		InitiatorUserID:       initiatorUserID,
		FireAt:                mediaPendingUntil,
		OriginatorUserID:      initiatorUserID,
		AccountableUserID:     prepared.accountableUser,
		ForceFreshSession:     pgtype.Bool{Bool: forceFreshSession, Valid: true},
		RuntimeMcpOverlay:     prepared.runtimeOverlay.Overlay,
		RuntimeConnectedApps:  prepared.runtimeOverlay.ConnectedApps,
		OriginatorSource:      prepared.attrSource,
		TriggerEvidenceKind:   prepared.attrEvidenceKind,
		TriggerEvidenceRefID:  chatSession.ID,
		ChannelContextRevision: pgtype.Int8{
			Int64: contextRevision, Valid: contextRevision > 0,
		},
	})
	if err != nil {
		return db.AgentTaskQueue{}, fmt.Errorf("create chat task: %w", err)
	}
	if requireDelivery {
		if _, err := qtx.CreateChannelTaskDeliveryFromSession(
			ctx, db.CreateChannelTaskDeliveryFromSessionParams{
				TaskID: task.ID, ChatSessionID: chatSession.ID,
				ContextRevision: contextRevision,
			},
		); err != nil {
			return db.AgentTaskQueue{}, fmt.Errorf("snapshot channel task delivery: %w", err)
		}
	}

	task, err = qtx.SetChatTaskInputOwnerSelf(ctx, task.ID)
	if err != nil {
		return db.AgentTaskQueue{}, fmt.Errorf("set channel chat task input owner: %w", err)
	}
	if err := qtx.LinkUnownedChannelChatMessagesToTask(
		ctx, db.LinkUnownedChannelChatMessagesToTaskParams{
			TaskID: task.ID, ChatSessionID: chatSession.ID,
		},
	); err != nil {
		return db.AgentTaskQueue{}, fmt.Errorf("seal channel chat task input: %w", err)
	}
	switch corrected, err := qtx.DeferChatTaskForSealedPendingMedia(ctx, task.ID); {
	case err == nil:
		task = corrected
	case !errors.Is(err, pgx.ErrNoRows):
		return db.AgentTaskQueue{}, fmt.Errorf("defer chat task for sealed pending media: %w", err)
	}
	if pendingFresh {
		if err := qtx.ClearChannelChatContextPendingFresh(
			ctx, db.ClearChannelChatContextPendingFreshParams{
				ChatSessionID: chatSession.ID, Revision: contextRevision,
			},
		); err != nil {
			return db.AgentTaskQueue{}, fmt.Errorf("clear channel context pending fresh: %w", err)
		}
		if err := qtx.ClearChannelChatSessionPendingFreshForRevision(
			ctx, db.ClearChannelChatSessionPendingFreshForRevisionParams{
				ChatSessionID: chatSession.ID, Revision: contextRevision,
			},
		); err != nil {
			return db.AgentTaskQueue{}, fmt.Errorf("clear channel pending fresh: %w", err)
		}
	}
	return task, nil
}

// sendDirectChatMessageWithOverride is sendDirectChatMessage with an M-359
// explicit pick (tier picker on the chat send).
func (s *TaskService) sendDirectChatMessageWithOverride(
	ctx context.Context,
	session db.ChatSession,
	agent db.Agent,
	initiatorUserID pgtype.UUID,
	content string,
	attachmentIDs []pgtype.UUID,
	uploaderType string,
	uploaderID pgtype.UUID,
	submission *chatSubmission,
	override TierTriggerOverride,
	mode ChatSendMode,
) (*DirectChatSendResult, error) {
	if session.IsProjectChannel {
		return nil, ErrChatSessionNotFound
	}
	// Build the per-task Composio overlay before the transaction — it can do
	// network I/O and must not run with a DB transaction open.
	overlay, err := s.buildRuntimeMCPOverlay(ctx, initiatorUserID, agent)
	if err != nil {
		return nil, err
	}

	// Full attribution for the chat sender, resolved before the tx (the policy read
	// + fallback must not run with a transaction open) — the same direct_human stamp
	// EnqueueChatTask writes. Without this the direct-chat path was a bypass: it set
	// originator_user_id but left accountable_user_id / source / evidence NULL,
	// violating the one-way invariant and dropping the audit source (MUL-4302 §2).
	attr := attribution.DirectHumanRun(initiatorUserID, attribution.EvidenceChat, session.ID)
	attr, err = s.applyAttributionFallback(ctx, attr, agent)
	if err != nil {
		return nil, err
	}
	attrSource, _, attrEvidenceKind, attrEvidenceRef := attributionCreateParams(ctx, attr)

	var out DirectChatSendResult
	if err := s.runInTx(ctx, func(qtx *db.Queries) error {
		// Serialise this send against a concurrent runtime rebind of the same
		// session (MUL-5163). The lock must be taken first and the agent re-read
		// under it: the runtime_id the caller loaded can already be stale by the
		// time we get here, and a send blocked behind a rebind would otherwise
		// resume and stamp its task with the runtime the switch just moved away
		// from — leaving the user with a "switched" confirmation and a reply
		// running on the old runtime. Locking chat_session first also matches the
		// delete path's lock order, so the two cannot deadlock.
		if _, err := qtx.LockChatSessionForRuntimeBind(ctx, session.ID); err != nil {
			if submission != nil && errors.Is(err, pgx.ErrNoRows) {
				return ErrChatSessionNotFound
			}
			return fmt.Errorf("lock chat session: %w", err)
		}
		currentSession, err := qtx.GetChatSession(ctx, session.ID)
		if err != nil {
			if submission != nil && errors.Is(err, pgx.ErrNoRows) {
				return ErrChatSessionNotFound
			}
			return fmt.Errorf("reload chat session: %w", err)
		}
		if submission != nil {
			response, err := submission.lookup(ctx, qtx)
			if err != nil {
				return err
			}
			if response != nil {
				out.Replayed = true
				out.Acceptance = response
				return nil
			}
		}
		if currentSession.Status != "active" {
			return ErrChatSessionArchived
		}
		if currentSession.AgentID != agent.ID {
			return ErrChatSessionAgentChanged
		}
		if currentSession.IsProjectMain {
			if !currentSession.ProjectID.Valid {
				return ErrProjectLeadInactive
			}
			proj, projErr := qtx.GetProjectInWorkspace(ctx, db.GetProjectInWorkspaceParams{
				ID:          currentSession.ProjectID,
				WorkspaceID: currentSession.WorkspaceID,
			})
			if errors.Is(projErr, pgx.ErrNoRows) {
				return ErrProjectLeadInactive
			}
			if projErr != nil {
				return fmt.Errorf("reload project for chat send: %w", projErr)
			}
			chat, chatErr := ProjectChatForSession(ctx, qtx, proj, currentSession.ID)
			if chatErr != nil {
				return fmt.Errorf("resolve project chat for send: %w", chatErr)
			}
			proj = chat.Project
			if proj.ArchivedAt.Valid || !proj.ChatSessionID.Valid || proj.ChatSessionID != currentSession.ID ||
				!proj.LeadAgentID.Valid || proj.LeadAgentID != currentSession.AgentID {
				return ErrProjectLeadInactive
			}
		}
		carrier, err := qtx.GetAgentForClaimUpdate(ctx, currentSession.AgentID)
		if err != nil {
			return fmt.Errorf("reload chat agent: %w", err)
		}
		if carrier.ArchivedAt.Valid {
			return ErrChatTaskAgentArchived
		}
		if !carrier.RuntimeID.Valid && !carrier.UseTiers && !roleRunEnabled(ctx, s, carrier) {
			return ErrChatTaskAgentNoRuntime
		}

		quotedMessageID, err := resolveQuotedChatMessage(ctx, qtx, session.ID, mode.QuotedMessageID)
		if err != nil {
			return err
		}

		// The database status of every newly-created task is "queued" until a
		// daemon claims it. Product queue semantics are positional instead: this
		// send is a follow-up only when another visible task in the same session
		// is already ahead of it. Deferred retries count because they resume an
		// older turn before this one. The session + agent locks serialize sibling
		// sends, retries, terminal writes, and claims around this read.
		position, err := qtx.GetChatSendPosition(ctx, session.ID)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("check direct chat queue position: %w", err)
		}
		out.Queued = position.ID.Valid
		// M-351 auto path, or the M-359 explicit pick when override is set.
		// Uses the pool (not qtx) for the capacity reads; the insert below
		// still runs in this tx so the row is atomic with the rest of the send.
		chatOverride := override
		chatOverride.ChatSessionID = session.ID
		tierRes, tierParked, _, tierErr := s.applyTierResolutionWithOverride(ctx, carrier, pgtype.UUID{}, nil, chatOverride, initiatorUserID)
		if tierErr != nil {
			return tierErr
		}
		tierExplicit := tierExplicitFlag(tierRes.tierID, override)

		// Plain human messages use the text-only supplement transport, minus
		// a member's explicit skill selection: the injection cannot invoke a
		// skill, so that message needs its own turn. Attachments ride fine —
		// the composer inlines each one's `/api/attachments/<id>/download`
		// markdown into the content, so a steered turn reads the references
		// like any channel-ingested message. Locking the turn serializes the
		// binding with every terminal transition.
		var task db.AgentTaskQueue
		canSteer := uploaderType == "member" && !util.HasActiveSkillRef(content)
		// Recheck order under the session lock even when the sending window
		// hasn't seen the queued follow-up yet. Explicit steering bypasses it.
		preserveOrder := mode.PreserveOrder && canSteer
		if mode.Steer && canSteer && !(preserveOrder && position.KeepOrder) {
			task, err = qtx.LockRunningChatTaskForSupplement(ctx, session.ID)
			if err != nil && !errors.Is(err, pgx.ErrNoRows) {
				return fmt.Errorf("find running chat turn: %w", err)
			}
			// Never steer a message into an outgoing Lead Agent's in-flight run
			// after a Lead hot-swap.
			out.Steered = err == nil && task.AgentID == currentSession.AgentID
			if err == nil && !out.Steered {
				task = db.AgentTaskQueue{}
			}
		}
		if out.Steered {
			out.Queued = false
		} else {
			// Record the direct sender, not the run's accountable human: an agent
			// using the chat API can have a human originator too. Old tasks without
			// this stamp keep text-only skill hints. Retries copy the task context.
			// A string-to-string map has no fallible JSON encoders.
			fields := map[string]string{"chat_input_actor_type": uploaderType}
			if out.Queued && preserveOrder {
				out.QueueAfterTaskID = util.UUIDToString(position.ID)
				fields["queue_after_task_id"] = out.QueueAfterTaskID
			}
			chatContext, _ := json.Marshal(fields)
			task, err = qtx.CreateChatTask(ctx, db.CreateChatTaskParams{
				Context:               chatContext,
				ID:                    dbid.NewV7(),
				AgentID:               session.AgentID,
				RuntimeID:             tierRes.runtimeID,
				ModelOverride:         tierRes.modelOverride,
				ThinkingLevelOverride: tierRes.thinkingLevel,
				ServiceTierOverride:   tierRes.serviceTier,
				TierID:                tierRes.tierID,
				TierMemberID:          tierRes.memberID,
				TierParked:            tierParked,
				TierExplicit:          tierExplicit,
				TierQualityFallback:   pgtype.Bool{Bool: tierRes.qualityFallback, Valid: tierRes.qualityFallback},
				TierQualityUnverified: pgtype.Bool{Bool: tierRes.qualityUnverified, Valid: tierRes.qualityUnverified},
				IsWarmResume:          pgtype.Bool{Bool: tierRes.isWarmResume, Valid: tierRes.isWarmResume},
				WarmWaitUntil:         tierRes.warmWaitUntil,
				Priority:              2, // medium priority for chat; matches EnqueueChatTask
				ChatSessionID:         session.ID,
				InitiatorUserID:       initiatorUserID,
				OriginatorUserID:      attr.UserID,
				AccountableUserID:     attr.AccountableUserID,
				ForceFreshSession:     pgtype.Bool{Bool: false, Valid: true},
				RuntimeMcpOverlay:     overlay.Overlay,
				RuntimeConnectedApps:  overlay.ConnectedApps,
				OriginatorSource:      attrSource,
				TriggerEvidenceKind:   attrEvidenceKind,
				TriggerEvidenceRefID:  attrEvidenceRef,
			})
			if err != nil {
				return fmt.Errorf("create direct chat task: %w", err)
			}
			// Claim this task's own input batch (chat_input_task_id = id) in the same
			// transaction, before the user message is written with task_id = task.id.
			task, err = qtx.SetChatTaskInputOwnerSelf(ctx, task.ID)
			if err != nil {
				return fmt.Errorf("stamp direct chat input owner: %w", err)
			}
		}
		out.Task = task

		// Adopt the onboarding kickoff, if this session still has an unowned one.
		// It is written by OpenMikaOnboardingChat with no task, so this is the
		// only thing that ever delivers it to a runtime — and it must happen
		// before the member's own row is written, so the batch reads as
		// "context, then their message" once ordered by created_at.
		//
		// A no-op for every other session: only Mika onboarding writes that kind,
		// and only the first send of one finds it unowned.
		if err := qtx.AdoptOrphanOnboardingKickoff(ctx, db.AdoptOrphanOnboardingKickoffParams{
			ChatSessionID: session.ID,
			TaskID:        task.ID,
		}); err != nil {
			return fmt.Errorf("adopt onboarding kickoff: %w", err)
		}

		// Initialize an explicitly empty Chat before inserting its first public
		// user message. The CAS query also protects a manual rename and competing
		// first send; keeping it in this transaction prevents a title-only commit.
		if title := chattitle.Derive(content); title != "" {
			if _, err := qtx.InitializeChatSessionTitle(ctx, db.InitializeChatSessionTitleParams{ID: session.ID, Title: title}); err == nil {
				out.InitialTitle = title
			} else if !errors.Is(err, pgx.ErrNoRows) {
				return fmt.Errorf("initialize direct chat title: %w", err)
			}
		}

		// Bind guidance to the root input batch, including when it joins a retry.
		// The delivery receipt still names the exact running attempt.
		msg, err := qtx.CreateChatMessage(ctx, db.CreateChatMessageParams{
			ID:              dbid.NewV7(),
			ChatSessionID:   session.ID,
			Role:            "user",
			Content:         content,
			TaskID:          chatInputOwnerID(task),
			MessageKind:     pgtype.Text{String: protocol.ChatMessageKindMessage, Valid: true},
			QuotedMessageID: quotedMessageID,
		})
		if err != nil {
			return fmt.Errorf("create user chat message: %w", err)
		}
		out.Message = msg

		if out.Steered {
			if err := qtx.CreateChatTaskSupplement(ctx, db.CreateChatTaskSupplementParams{
				TaskID: task.ID, MessageID: msg.ID, ChatSessionID: session.ID,
				WorkspaceID: session.WorkspaceID, AuthorID: initiatorUserID,
			}); err != nil {
				return fmt.Errorf("bind chat supplement: %w", err)
			}
		}

		if len(attachmentIDs) > 0 {
			bound, err := qtx.LinkAttachmentsToChatMessage(ctx, db.LinkAttachmentsToChatMessageParams{
				ChatMessageID: msg.ID,
				ChatSessionID: session.ID,
				WorkspaceID:   session.WorkspaceID,
				UploaderType:  uploaderType,
				UploaderID:    uploaderID,
				AttachmentIds: attachmentIDs,
			})
			if err != nil {
				return fmt.Errorf("link chat attachments: %w", err)
			}
			out.BoundAttachmentIDs = bound

			// An explicitly empty /new Chat can receive its first turn from a
			// first-party client. For an attachment-only turn, initialize the
			// title from the first attachment that was actually bound. The media
			// title CAS runs after the message insert by design and still refuses
			// to overwrite a manual rename or a competing first message.
			if out.InitialTitle == "" && strings.TrimSpace(content) == "" && len(bound) > 0 {
				attachments, err := qtx.ListAttachmentsByChatMessage(ctx, db.ListAttachmentsByChatMessageParams{
					ChatMessageID: msg.ID,
					WorkspaceID:   session.WorkspaceID,
				})
				if err != nil {
					return fmt.Errorf("list bound chat attachments for title: %w", err)
				}
				if len(attachments) > 0 {
					title := chattitle.Derive(attachments[0].Filename)
					if title != "" {
						if _, err := qtx.InitializeChatSessionMediaTitle(ctx, db.InitializeChatSessionMediaTitleParams{
							ID: session.ID, MessageID: msg.ID, Title: title,
						}); err == nil {
							out.InitialTitle = title
						} else if !errors.Is(err, pgx.ErrNoRows) {
							return fmt.Errorf("initialize direct attachment chat title: %w", err)
						}
					}
				}
			}
		}

		if err := qtx.TouchChatSession(ctx, session.ID); err != nil {
			return fmt.Errorf("touch chat session: %w", err)
		}
		if submission != nil {
			return submission.store(ctx, qtx, &out, len(attachmentIDs) > 0)
		}
		return nil
	}); err != nil {
		slog.Error("direct chat send failed",
			"chat_session_id", util.UUIDToString(session.ID),
			"agent_id", util.UUIDToString(session.AgentID),
			"error", err)
		return nil, err
	}

	if out.Replayed {
		return &out, nil
	}
	if out.Steered {
		return &out, nil
	}
	slog.Info("direct chat task enqueued",
		"task_id", util.UUIDToString(out.Task.ID),
		"chat_session_id", util.UUIDToString(session.ID),
		"agent_id", util.UUIDToString(session.AgentID))
	s.RecordHumanDelegation(ctx, attr)
	// Notify only after commit. See EnqueueTaskForIssue for ordering rationale.
	s.broadcastTaskEvent(ctx, protocol.EventTaskQueued, out.Task)
	s.NotifyTaskEnqueued(ctx, out.Task)
	return &out, nil
}

// claimTaskWithOutcome is claimTask plus the terminal outcome string, so the
// batch loop can tell an agent-level fence (no_capacity: skip the agent on
// every remaining runtime) from a runtime/tier-level fence
// (runtime_no_capacity, tier_no_capacity, no_tasks: try the agent's next
// runtime). M-897: the batch loop used to dedupe by agent alone, so one older
// task stamped on a full runtime starved that agent's newer tasks already
// stamped on runtimes with free slots.
func (s *TaskService) claimTaskWithOutcome(ctx context.Context, agentID, runtimeID pgtype.UUID, scope claimScope) (*db.AgentTaskQueue, string, error) {
	start := time.Now()
	outcome := "unknown"
	var getAgentMs, countRunningMs, claimAgentMs, reanchorMs, updateStatusMs, dispatchMs int64
	var claimed *db.AgentTaskQueue
	var reclaimCheckAfter time.Time
	var decisionDetail claimDecisionDetail
	defer func() {
		s.maybeLogClaimSlow(agentID, outcome, start, getAgentMs, countRunningMs, claimAgentMs, reanchorMs, updateStatusMs, dispatchMs)
		s.recordClaimDecision(agentID, runtimeID, outcome, scope, decisionDetail)
		// Work was visible and nothing was claimed. When that is the
		// per-(issue, agent) serialization, name the run holding it instead of
		// leaving the queue unexplained (M-769). Other fences that produce the
		// same shape (runtime liveness, a lost race) have no blocking run, so
		// the lookup simply finds nothing. Only on this already-inconclusive
		// path, so a healthy claim pays nothing.
		if outcome == claimOutcomeNoTasks && scope.hasCandidate {
			s.logClaimFence(ctx, agentID, runtimeID)
		}
	}()

	err := s.runInTx(ctx, func(qtx *db.Queries) error {
		t0 := time.Now()
		agent, err := qtx.GetAgentForClaimUpdate(ctx, agentID)
		getAgentMs = time.Since(t0).Milliseconds()
		if err != nil {
			outcome = "error_get_agent"
			if errors.Is(err, pgx.ErrNoRows) {
				return fmt.Errorf("agent not found: %w", err)
			}
			return fmt.Errorf("lock agent for task claim: %w", err)
		}
		claimRuntimeID := runtimeID
		if !claimRuntimeID.Valid {
			claimRuntimeID = agent.RuntimeID
		}
		if !claimRuntimeID.Valid {
			outcome = "no_runtime"
			return nil
		}
		// A daemon may still hold a stale candidate after the agent is rebound.
		// Reject it before doing capacity work. ClaimAgentTask repeats the fence
		// before its state transition; the claim handler then rechecks the freshly
		// loaded Agent before returning any payload. Runtime mutation paths settle
		// the remaining queued rows: teardown and revocation cancel them, and
		// UpdateAgent re-stamps them to the new runtime.
		// M-351: tier-stamped candidates carry their own enqueue-time runtime;
		// the agent's current single runtime must not reject them here. The SQL
		// fence (ClaimAgentTask + batch candidates) still enforces owner and
		// visibility per row, and provider_slots is rechecked after the claim
		// below so the two-enqueue race cannot oversubscribe a tier.
		// M-499 slice 2: a Role has no runtime of its own — the tier stamp on
		// the task routed it, so the agent's NULL binding is not a mismatch.
		if runtimeID.Valid && agent.RuntimeID != runtimeID && !agent.UseTiers && !roleRunEnabled(ctx, s, agent) {
			outcome = "runtime_mismatch"
			return nil
		}

		t0 = time.Now()
		running, err := qtx.CountRunningTasks(ctx, agentID)
		countRunningMs = time.Since(t0).Milliseconds()
		if err != nil {
			outcome = "error_count_running"
			return fmt.Errorf("count running tasks: %w", err)
		}
		if running >= int64(agent.MaxConcurrentTasks) {
			decisionDetail = claimDecisionDetail{running: running, maxConcurrent: int64(agent.MaxConcurrentTasks)}
			outcome = "no_capacity"
			return nil
		}

		// Runtime-wide cap (GitHub #9626): several agents can share one
		// runtime (e.g. one local GPU), so the per-agent cap alone cannot
		// keep their combined work bounded.
		//
		// The lock is taken before the cap is read, on every claim. The cap
		// update (UpdateAgentRuntimeMaxConcurrentTasks in the handler) takes
		// the same lock before committing, so once a PATCH returns, no claim
		// can still commit against the old value: a claim either finished
		// before the update got the lock, or reads the new value after it.
		// Reading the cap first and locking only when it is set would let a
		// claim that waited on the lock (or read NULL) dispatch against a
		// stale cap. Claims on one runtime are already short and nearly
		// serial (one daemon per runtime), so the extra lock is cheap.
		if err := qtx.LockRuntimeClaimCapacity(ctx, claimRuntimeID); err != nil {
			outcome = claimOutcomeErrorCountRunning
			return fmt.Errorf("lock runtime claim capacity: %w", err)
		}
		runtimeCap, err := qtx.GetAgentRuntimeMaxConcurrentTasks(ctx, claimRuntimeID)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			outcome = claimOutcomeErrorCountRunning
			return fmt.Errorf("get runtime concurrency cap: %w", err)
		}
		if err == nil && runtimeCap.Valid {
			runtimeRunning, err := qtx.CountActiveTasksByRuntime(ctx, claimRuntimeID)
			if err != nil {
				outcome = claimOutcomeErrorCountRunning
				return fmt.Errorf("count runtime running tasks: %w", err)
			}
			if runtimeRunning >= int64(runtimeCap.Int32) {
				decisionDetail = claimDecisionDetail{running: runtimeRunning, maxConcurrent: int64(runtimeCap.Int32)}
				outcome = claimOutcomeRuntimeNoCapacity
				return nil
			}
		}
		if stop, err := s.checkMachineRuntimeLimitOnClaimMMX(ctx, qtx, claimRuntimeID, &outcome, &decisionDetail); err != nil {
			return err
		} else if stop {
			return nil
		}
		countRunningMs = time.Since(t0).Milliseconds()

		t0 = time.Now()
		reclaimCheckAfter = t0.Add(claimResponseRecoveryWindow + ReclaimCheckHintSafetyMargin)
		task, err := qtx.ClaimAgentTask(ctx, db.ClaimAgentTaskParams{
			AgentID:          agentID,
			RuntimeID:        claimRuntimeID,
			PrepareLeaseSecs: prepareLeaseDuration.Seconds(),
		})
		claimAgentMs = time.Since(t0).Milliseconds()
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				outcome = "no_tasks"
				return nil
			}
			outcome = "error_claim"
			return fmt.Errorf("claim task: %w", err)
		}
		if err := s.stampClaimInstanceMMX(ctx, qtx, task); err != nil {
			outcome = "error_claim"
			return fmt.Errorf("stamp claim instance: %w", err)
		}

		// An idle task-owned direct-chat row may already be visible as the
		// positional queue head. Normal completion reanchors a successor beside
		// the assistant outcome before commit; this claim-time query is the
		// compatibility fallback for an older or otherwise out-of-order row.
		// It only moves that row inside the claim transaction, so full-list and
		// cursor readers see the corrected boundary once it is dispatched. Retry
		// children keep the root input owner and stale-dispatch reclaim uses a
		// separate query, so neither path moves an already-visible turn again.
		if task.ChatSessionID.Valid && task.ChatInputTaskID.Valid && task.ChatInputTaskID == task.ID {
			t0 = time.Now()
			if err := qtx.ReanchorClaimedDirectChatInput(ctx, db.ReanchorClaimedDirectChatInputParams{
				DispatchedAt: task.DispatchedAt,
				TaskID:       task.ID,
			}); err != nil {
				reanchorMs = time.Since(t0).Milliseconds()
				outcome = "error_reanchor_chat_input"
				return fmt.Errorf("reanchor claimed direct chat input: %w", err)
			}
			reanchorMs = time.Since(t0).Milliseconds()
		}

		if requeued, capOutcome, capErr := enforceClaimTierCapacityInTx(ctx, qtx, task); capErr != nil {
			outcome = capOutcome
			return capErr
		} else if requeued {
			outcome = capOutcome
			return nil
		}

		claimedTask := task
		claimed = &claimedTask
		return nil
	})
	if err != nil {
		if outcome == "unknown" {
			outcome = "error_transaction"
		}
		return nil, outcome, err
	}
	if claimed == nil {
		return nil, outcome, nil
	}
	s.trackTaskForReclaim(*claimed, reclaimCheckAfter)

	slog.Info("task claimed", "task_id", util.UUIDToString(claimed.ID), "agent_id", util.UUIDToString(agentID))
	s.captureTaskDispatched(ctx, *claimed)

	// Refresh agent status from active tasks. This avoids a stale unconditional
	// working write racing after a just-cancelled claim.
	t0 := time.Now()
	s.ReconcileAgentStatus(ctx, agentID)
	updateStatusMs = time.Since(t0).Milliseconds()

	// Broadcast task:dispatch. ResolveTaskWorkspaceID inside this path can
	// re-query issue/chat_session/autopilot_run, so it can also be a real
	// contributor to claim latency.
	t0 = time.Now()
	s.broadcastTaskDispatch(ctx, *claimed)
	dispatchMs = time.Since(t0).Milliseconds()

	outcome = "claimed"
	return claimed, outcome, nil
}

// loadDelegatedFailureRecoveryTargetFiltered is the same validation with an
// explicit infra filter. Signal creation uses the filtered form. Replay loads
// unfiltered and applies the suppression decision itself so the escape hatch's
// intentional wake stays dispatchable.
func loadDelegatedFailureRecoveryTargetFiltered(ctx context.Context, q *db.Queries, failed db.AgentTaskQueue, filterInfra bool) (*delegatedFailureRecoveryTarget, error) {
	if filterInfra && failed.FailureReason.Valid && taskfailure.IsInfraFailure(failed.FailureReason.String) {
		return nil, nil
	}
	if failed.Status != "failed" || !failed.DelegatedFromTaskID.Valid || failed.AutopilotRunID.Valid ||
		(failed.TriggerEvidenceKind.Valid && failed.TriggerEvidenceKind.String == string(attribution.EvidenceDelegatedFailure)) {
		return nil, nil
	}
	hasRetry, err := q.HasRetryTaskForParent(ctx, failed.ID)
	if err != nil {
		return nil, fmt.Errorf("check retry child: %w", err)
	}
	if hasRetry {
		return nil, nil
	}
	source, err := q.GetAgentTask(ctx, failed.DelegatedFromTaskID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, nil
		}
		return nil, fmt.Errorf("load source task: %w", err)
	}
	if source.AutopilotRunID.Valid || !source.IssueID.Valid || source.AgentID == failed.AgentID {
		return nil, nil
	}
	issue, err := q.GetIssue(ctx, source.IssueID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, nil
		}
		return nil, fmt.Errorf("load source issue: %w", err)
	}
	coordinatorID := source.AgentID
	leaderSquad := squadDirectHandoffLeader(ctx, q, issue, failed, source)
	if leaderSquad != nil {
		coordinatorID = leaderSquad.LeaderID
	}
	agent, err := q.GetAgent(ctx, coordinatorID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, nil
		}
		return nil, fmt.Errorf("load source agent: %w", err)
	}
	if agent.ArchivedAt.Valid || !agent.RuntimeID.Valid || agent.WorkspaceID != issue.WorkspaceID || agent.ID == failed.AgentID {
		return nil, nil
	}
	return &delegatedFailureRecoveryTarget{failed: failed, source: source, issue: issue, agent: agent, leaderSquad: leaderSquad}, nil
}

func (s *TaskService) ensureDelegatedFailureRecoveryCommentFiltered(ctx context.Context, failedID pgtype.UUID, filterInfra bool) (*delegatedFailureRecoveryTarget, bool, error) {
	var target *delegatedFailureRecoveryTarget
	var handoff db.ActivityLog
	created := false
	if err := s.runInTx(ctx, func(qtx *db.Queries) error {
		failed, err := qtx.GetAgentTaskForDelegatedFailureUpdate(ctx, failedID)
		if err != nil {
			return fmt.Errorf("lock failed task: %w", err)
		}
		target, err = loadDelegatedFailureRecoveryTargetFiltered(ctx, qtx, failed, filterInfra)
		if err != nil || target == nil {
			return err
		}
		comment, err := qtx.GetDelegatedFailureRecoveryComment(ctx, db.GetDelegatedFailureRecoveryCommentParams{
			IssueID:      target.issue.ID,
			WorkspaceID:  target.issue.WorkspaceID,
			SourceTaskID: failed.ID,
		})
		if err == nil {
			target.comment = comment
			return nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("find recovery comment: %w", err)
		}
		parentID := delegatedFailureRecoveryParentID(ctx, qtx, target)
		createdComment, err := qtx.CreateComment(ctx, db.CreateCommentParams{
			ID:           dbid.NewV7(),
			IssueID:      target.issue.ID,
			WorkspaceID:  target.issue.WorkspaceID,
			AuthorType:   "system",
			AuthorID:     pgtype.UUID{Valid: true},
			Content:      delegatedFailureRecoveryContent(ctx, qtx, target),
			Type:         delegatedFailureRecoveryCommentType,
			ParentID:     parentID,
			SourceTaskID: failed.ID,
		})
		if err != nil {
			return fmt.Errorf("create recovery comment: %w", err)
		}
		target.comment = createdComment.Comment()
		created = true
		if target.leaderSquad != nil {
			handoff, err = createSquadFailureHandoff(ctx, qtx, target)
			if err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		return nil, false, err
	}
	if target == nil {
		return nil, false, nil
	}
	if handoff.ID.Valid {
		s.publishSquadHandoffActivity(handoff)
	}
	if created && s.Bus != nil {
		s.Bus.Publish(events.Event{
			Type:        protocol.EventCommentCreated,
			WorkspaceID: util.UUIDToString(target.issue.WorkspaceID),
			ActorType:   "system",
			ActorID:     "",
			Payload: map[string]any{
				"comment":      commentEventFields(target.comment),
				"issue_title":  target.issue.Title,
				"issue_status": target.issue.Status,
			},
		})
	}
	return target, created, nil
}
