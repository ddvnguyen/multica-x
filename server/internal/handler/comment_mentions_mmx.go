package handler

import (
	"context"
	"strings"

	"github.com/jackc/pgx/v5/pgtype"
	obsmetrics "github.com/multica-ai/multica/server/internal/metrics"
	"github.com/multica-ai/multica/server/internal/service"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// triggerRequesterFor resolves the M-423 manual-only requester: member
// authors are their own requester; agent authors inherit the top-of-chain
// human originator when one exists, else invalid (manual-only fails closed —
// an agent hop never borrows owner authority it cannot prove).
func triggerRequesterFor(authorType, authorID, originatorUserID string) pgtype.UUID {
	if authorType == "member" {
		if id, err := util.ParseUUID(authorID); err == nil {
			return id
		}
		return pgtype.UUID{}
	}
	if originatorUserID != "" {
		if id, err := util.ParseUUID(originatorUserID); err == nil {
			return id
		}
	}
	return pgtype.UUID{}
}

// resolveExplicitTierID validates an `@Role#tier` name once (M-359, M-647)
// and returns the tier UUID: the tier must exist in the issue's workspace, be
// enabled, be in the Role's role-keyed list, and — when manual-only — be
// picked by a workspace owner. Only a Role may name a tier. A tier inherited
// from a retired-agent alias (aliasDerived) is server-derived, not a pick,
// and keeps the pre-M-647 behavior. Empty name = plain mention, normal resolver.
func (h *Handler) resolveExplicitTierID(ctx context.Context, issue db.Issue, agent db.Agent, tierName string, requester pgtype.UUID, aliasDerived bool) (pgtype.UUID, error) {
	if tierName == "" {
		return pgtype.UUID{}, nil
	}
	tier, err := h.TaskService.LookupExplicitTierAs(ctx, agent, issue.WorkspaceID, tierName, requester)
	if err != nil {
		// LookupExplicitTier's unknown-tier sentinel IS ErrExplicitTierUnavailable
		// (same value), so errors.Is maps it; anything else is infrastructure.
		return pgtype.UUID{}, err
	}
	// M-647: the name lookup above only narrows a Role's list when the legacy
	// use_tiers flag is on. Production Roles leave it off, so re-check at the
	// write boundary: plain Agents cannot pick tiers at all, and a Role may
	// only pick from its own role-keyed list. Server-derived alias presets are
	// exempt — they are not a user pick.
	if !aliasDerived {
		if _, err := h.TaskService.ValidateExplicitRoleTier(ctx, agent, tier.ID, requester); err != nil {
			return pgtype.UUID{}, err
		}
	}
	return tier.ID, nil
}

// resolveTierTriggerOverride turns a trigger's TierName (`@agent#tier` suffix,
// M-359) into a service TierTriggerOverride. Empty TierName = plain `@agent`,
// zero override, normal resolver. Unknown/disabled tier (or a tier not
// selected for a use_tiers agent) returns ErrExplicitTierUnavailable so the
// sender gets tier_unavailable; a full/offline tier resolves to its UUID here
// and parks at enqueue (tier_waiting_capacity), never falling back.
func (h *Handler) resolveTierTriggerOverride(ctx context.Context, issue db.Issue, trigger commentAgentTrigger) (service.TierTriggerOverride, error) {
	// TierID was validated when the trigger resolved; reuse it directly.
	// A full/offline tier parks at enqueue (tier_waiting_capacity), never
	// falling back. The trigger-time requester rides along so the enqueue
	// owner gate re-checks the same human.
	return service.TierTriggerOverride{TierID: trigger.TierID, Requester: trigger.Requester}, nil
}

// resolveMentionedAgentCommentTriggersMMX hoists loop-invariant reads and
// batches entity, permission, readiness, and pending-slot lookups so mention
// trigger resolution executes O(1) SQL queries regardless of mention count.
func (h *Handler) resolveMentionedAgentCommentTriggersMMX(ctx context.Context, issue db.Issue, mentions []util.Mention, authorType, authorID string, opts commentTriggerComputeOptions) ([]commentAgentTrigger, []commentMentionTarget) {
	if len(mentions) == 0 {
		return nil, nil
	}
	wsID := uuidToString(issue.WorkspaceID)
	triggers := make([]commentAgentTrigger, 0, len(mentions))
	// seen dedups EXECUTION by resolved agent id: two mentions resolving to the
	// same agent enqueue only one task. Mapping to the trigger's index lets a
	// squad-leader mention UPGRADE an already-added plain @agent trigger for the
	// same agent — the leader task is a strict superset (it sets is_leader_task
	// and squad_id so the daemon injects the squad briefing), so the merged run
	// must carry that role regardless of mention order.
	seen := make(map[string]int, len(mentions))
	add := func(trigger commentAgentTrigger) {
		// M-359: dedup key is agent + tier slot. Same agent + same tier
		// coalesces; `@a#x` vs `@a#y` and plain `@a` vs `@a#x` are
		// distinct triggers and must each run — never silently collapse.
		id := uuidToString(trigger.Agent.ID) + ":" + uuidToString(trigger.TierID)
		if idx, ok := seen[id]; ok {
			if triggers[idx].Source != commentTriggerSourceMentionSquadLeader &&
				trigger.Source == commentTriggerSourceMentionSquadLeader {
				triggers[idx] = trigger
			}
			return
		}
		seen[id] = len(triggers)
		triggers = append(triggers, trigger)
	}
	// targets record one outcome per EXPLICIT mention — deduped by the target
	// the user named (type:id), NOT by executing agent — so no explicitly-named
	// target is silently dropped even when its run coalesces with another's.
	var targets []commentMentionTarget
	targetSeen := make(map[string]struct{}, len(mentions))
	addTarget := func(t commentMentionTarget) {
		key := t.TargetType + ":" + t.TargetID
		if _, ok := targetSeen[key]; ok {
			return
		}
		targetSeen[key] = struct{}{}
		targets = append(targets, t)
	}
	// blockTarget records a mention that will not fire. The invoke gate is
	// evaluated BEFORE any archived/runtime state is read, so a caller who
	// cannot invoke a private target learns only the generic
	// invocation_not_allowed and can never enumerate the target's existence or
	// state from the reason code.
	blockTarget := func(targetType, targetID string, reason DispatchReasonCode) {
		addTarget(commentMentionTarget{TargetType: targetType, TargetID: targetID, Status: DispatchBlocked, ReasonCode: reason})
	}
	// blockUnusableTarget is blockTarget for the verdicts that also need a
	// durable trace. Every author gets it, including a human: the chip and toast
	// carry the reason code but not the repair command, and an agent-authored
	// mention has nobody watching a response at all.
	blockUnusableTarget := func(targetType, targetID string, agent db.Agent, verdict service.AgentVerdict) {
		notice := &blockedRuntimeNotice{agent: agent, verdict: verdict}
		if !service.RuntimeBlockedNeedsNotice(verdict.Reason) {
			notice = nil
		}
		addTarget(commentMentionTarget{
			TargetType: targetType, TargetID: targetID,
			Status: DispatchBlocked, ReasonCode: verdict.Reason, unusable: notice,
		})
	}

	// Phase 1: pre-scan mentions to collect unique valid squad, preset, and
	// direct agent UUIDs while preserving malformed IDs for target_unavailable
	// reporting in original mention order.
	type parsedMention struct {
		mention util.Mention
		id      pgtype.UUID
		idStr   string
		valid   bool
	}
	parsed := make([]parsedMention, len(mentions))
	var (
		squadUUIDs       []pgtype.UUID
		presetUUIDs      []pgtype.UUID
		directAgentUUIDs []pgtype.UUID
		hasAgentOrPreset bool
	)
	seenSquadIDs := make(map[string]struct{})
	seenPresetIDs := make(map[string]struct{})
	seenDirectAgentIDs := make(map[string]struct{})

	appendUniqueUUID := func(dst *[]pgtype.UUID, seenMap map[string]struct{}, id pgtype.UUID) {
		key := uuidToString(id)
		if _, ok := seenMap[key]; ok {
			return
		}
		seenMap[key] = struct{}{}
		*dst = append(*dst, id)
	}

	for i, m := range mentions {
		pm := parsedMention{mention: m}
		switch m.Type {
		case "squad":
			if u, err := util.ParseUUID(m.ID); err == nil {
				pm.id = u
				pm.idStr = uuidToString(u)
				pm.valid = true
				appendUniqueUUID(&squadUUIDs, seenSquadIDs, u)
			}
		case "preset":
			if u, err := util.ParseUUID(m.ID); err == nil {
				pm.id = u
				pm.idStr = uuidToString(u)
				pm.valid = true
				hasAgentOrPreset = true
				appendUniqueUUID(&presetUUIDs, seenPresetIDs, u)
			}
		case "agent":
			if u, err := util.ParseUUID(m.ID); err == nil {
				pm.id = u
				pm.idStr = uuidToString(u)
				pm.valid = true
				hasAgentOrPreset = true
				appendUniqueUUID(&directAgentUUIDs, seenDirectAgentIDs, u)
			}
		}
		parsed[i] = pm
	}

	// Include the issue's assigned squad in the same batch when an @agent or
	// @preset mention may promote its leader into the squad-leader role.
	wantAssignedSquad := hasAgentOrPreset && issue.AssigneeType.Valid && issue.AssigneeType.String == "squad" && issue.AssigneeID.Valid
	if wantAssignedSquad {
		appendUniqueUUID(&squadUUIDs, seenSquadIDs, issue.AssigneeID)
	}

	// Phase 2: batch-load squads, workspace preset toggle, presets, and legacy
	// preset aliases in O(1) queries.
	squadsByID := make(map[string]db.Squad, len(squadUUIDs))
	if len(squadUUIDs) > 0 {
		if rows, err := h.Queries.GetSquadsInWorkspaceByIDs(ctx, db.GetSquadsInWorkspaceByIDsParams{
			Ids:         squadUUIDs,
			WorkspaceID: issue.WorkspaceID,
		}); err == nil {
			for _, s := range rows {
				squadsByID[uuidToString(s.ID)] = s
			}
		}
	}
	var assignedSquad *db.Squad
	if wantAssignedSquad {
		if s, ok := squadsByID[uuidToString(issue.AssigneeID)]; ok {
			assignedSquad = &s
		}
	}

	presetsEnabled := false
	presetsByID := make(map[string]db.ListAgentPresetsWithTierByIDsRow, len(presetUUIDs))
	if len(presetUUIDs) > 0 {
		if enabled, err := h.Queries.IsWorkspaceAgentPresetsEnabled(ctx, issue.WorkspaceID); err == nil && enabled {
			presetsEnabled = true
			if rows, err := h.Queries.ListAgentPresetsWithTierByIDs(ctx, db.ListAgentPresetsWithTierByIDsParams{
				Ids:         presetUUIDs,
				WorkspaceID: issue.WorkspaceID,
			}); err == nil {
				for _, row := range rows {
					presetsByID[uuidToString(row.ID)] = row
				}
			}
		}
	}

	aliasesByLegacyID := make(map[string]db.ListAgentPresetAliasesByLegacyAgentIDsRow, len(directAgentUUIDs))
	var aliasLookupErr error
	if len(directAgentUUIDs) > 0 {
		rows, err := h.Queries.ListAgentPresetAliasesByLegacyAgentIDs(ctx, db.ListAgentPresetAliasesByLegacyAgentIDsParams{
			WorkspaceID:    issue.WorkspaceID,
			LegacyAgentIds: directAgentUUIDs,
		})
		if err != nil {
			aliasLookupErr = err
		} else {
			for _, row := range rows {
				aliasesByLegacyID[uuidToString(row.LegacyAgentID)] = row
			}
		}
	}

	// Phase 3: collect all resolved agent UUIDs (squad leaders, presets,
	// canonical alias targets, direct agents) and batch-load them in one query.
	var agentUUIDs []pgtype.UUID
	seenAgentIDs := make(map[string]struct{})
	for _, pm := range parsed {
		if !pm.valid {
			continue
		}
		switch pm.mention.Type {
		case "squad":
			if squad, ok := squadsByID[pm.idStr]; ok {
				appendUniqueUUID(&agentUUIDs, seenAgentIDs, squad.LeaderID)
			}
		case "preset":
			if !presetsEnabled {
				continue
			}
			if row, ok := presetsByID[pm.idStr]; ok && row.TierName != "" {
				appendUniqueUUID(&agentUUIDs, seenAgentIDs, row.AgentID)
			}
		case "agent":
			if aliasLookupErr != nil {
				continue
			}
			if alias, ok := aliasesByLegacyID[pm.idStr]; ok {
				if alias.AliasCount == 1 && alias.TierName != "" {
					appendUniqueUUID(&agentUUIDs, seenAgentIDs, alias.CanonicalAgentID)
				}
			} else {
				appendUniqueUUID(&agentUUIDs, seenAgentIDs, pm.id)
			}
		}
	}

	agentsByID := make(map[string]db.Agent, len(agentUUIDs))
	var resolvedAgents []db.Agent
	if len(agentUUIDs) > 0 {
		if rows, err := h.Queries.GetAgentsInWorkspaceByIDs(ctx, db.GetAgentsInWorkspaceByIDsParams{
			Ids:         agentUUIDs,
			WorkspaceID: issue.WorkspaceID,
		}); err == nil {
			resolvedAgents = rows
			for _, a := range rows {
				agentsByID[uuidToString(a.ID)] = a
			}
		}
	}

	// Phase 4: preload caller membership and invocation allow-lists once, then
	// gate permitted non-archived agents before any runtime or pending lookups
	// so unauthorized callers never trigger runtime reads or learn target state.
	var invokeCtx *preloadedInvokeContext
	var permittedActiveAgents []db.Agent
	if len(resolvedAgents) > 0 {
		invokeCtx = h.preloadInvokeContext(ctx, resolvedAgents, authorType, authorID, opts.OriginatorUserID, wsID)
		permittedActiveAgents = make([]db.Agent, 0, len(resolvedAgents))
		for _, a := range resolvedAgents {
			if invokeCtx.allowed(a) && !a.ArchivedAt.Valid {
				permittedActiveAgents = append(permittedActiveAgents, a)
			}
		}
	}

	// Phase 5: batch-load runtime readiness via RuntimeLookup.GetMany and
	// thread-scoped pending task slots (with hoisted issue review HEAD SHA).
	var readinessByAgentID map[string]service.AgentVerdict
	if len(permittedActiveAgents) > 0 {
		readinessByAgentID, _ = service.AgentReadinessBatch(ctx, h.runtimeLookup(obsmetrics.RuntimeLookupSourceComment), permittedActiveAgents)
	}

	type pendingSlotKey struct {
		agentID string
		tierID  string
	}
	var pendingSlots map[pendingSlotKey]struct{}
	var pendingErr error
	if opts.ThreadCommentID.Valid && len(permittedActiveAgents) > 0 {
		candidatePendingIDs := make([]pgtype.UUID, 0, len(permittedActiveAgents))
		for _, a := range permittedActiveAgents {
			if verdict, ok := readinessByAgentID[uuidToString(a.ID)]; ok && verdict.Blocked() {
				continue
			}
			candidatePendingIDs = append(candidatePendingIDs, a.ID)
		}
		if len(candidatePendingIDs) > 0 {
			// Key dedup on the reviewed head so re-pushing to the PR mid-review
			// invalidates dedup and a fresh run enqueues against the new HEAD (TEN-356).
			headSha := h.TaskService.ResolveIssueReviewSHAParam(ctx, issue.ID)
			pendingSlots = make(map[pendingSlotKey]struct{})
			const zeroTierUUID = "00000000-0000-0000-0000-000000000000"
			recordSlot := func(agentID, effectiveTierID pgtype.UUID) {
				tid := uuidToString(effectiveTierID)
				if tid == zeroTierUUID {
					tid = ""
				}
				pendingSlots[pendingSlotKey{agentID: uuidToString(agentID), tierID: tid}] = struct{}{}
			}
			if opts.ExcludeTriggerCommentID.Valid {
				rows, err := h.Queries.ListPendingTaskAgentTiersForIssueExcludingTriggerCommentInThread(ctx, db.ListPendingTaskAgentTiersForIssueExcludingTriggerCommentInThreadParams{
					WorkspaceID:             issue.WorkspaceID,
					IssueID:                 issue.ID,
					AgentIds:                candidatePendingIDs,
					ExcludeTriggerCommentID: opts.ExcludeTriggerCommentID,
					HeadSha:                 headSha,
					ThreadCommentID:         opts.ThreadCommentID,
				})
				if err != nil {
					pendingErr = err
				} else {
					for _, row := range rows {
						recordSlot(row.AgentID, row.EffectiveTierID)
					}
				}
			} else {
				rows, err := h.Queries.ListPendingTaskAgentTiersForIssueInThread(ctx, db.ListPendingTaskAgentTiersForIssueInThreadParams{
					WorkspaceID:     issue.WorkspaceID,
					IssueID:         issue.ID,
					AgentIds:        candidatePendingIDs,
					HeadSha:         headSha,
					ThreadCommentID: opts.ThreadCommentID,
				})
				if err != nil {
					pendingErr = err
				} else {
					for _, row := range rows {
						recordSlot(row.AgentID, row.EffectiveTierID)
					}
				}
			}
		}
	}

	// Hoisted lazy-once loader for opts.AuthoringTaskID so self-mention checks
	// read GetAgentTask at most once per call.
	var (
		authoringTaskLoaded bool
		authoringTask       db.AgentTaskQueue
		authoringTaskErr    error
	)
	getAuthoringTask := func() (db.AgentTaskQueue, error) {
		if !authoringTaskLoaded {
			authoringTask, authoringTaskErr = h.Queries.GetAgentTask(ctx, opts.AuthoringTaskID)
			authoringTaskLoaded = true
		}
		return authoringTask, authoringTaskErr
	}

	// Deduplicate explicit tier lookups by (agent_id, tierName, aliasDerived)
	// within this call so repeated mentions of the same tiered agent/preset do
	// not repeat tier queries.
	type explicitTierCacheKey struct {
		agentID      string
		tierName     string
		aliasDerived bool
	}
	type explicitTierCacheVal struct {
		tierID pgtype.UUID
		err    error
	}
	explicitTierCache := make(map[explicitTierCacheKey]explicitTierCacheVal)
	requester := triggerRequesterFor(authorType, authorID, opts.OriginatorUserID)

	// Phase 6: evaluate mentions in original order using preloaded state.
	for _, pm := range parsed {
		m := pm.mention
		if m.Type == "squad" {
			// @squad mention → trigger the squad's leader agent.
			// The mention id comes from untrusted comment text and MentionRe
			// accepts any hex/dash run (`mention://squad/-`), so it is parsed
			// with the error-returning ParseUUID — the Must* variant would
			// panic the request, and on the create path the comment row is
			// already committed by then. A malformed id is indistinguishable
			// from a well-formed id that owns no squad: same target_unavailable
			// outcome, no run.
			if !pm.valid {
				blockTarget("squad", m.ID, ReasonTargetUnavailable)
				continue
			}
			squad, ok := squadsByID[pm.idStr]
			if !ok {
				blockTarget("squad", m.ID, ReasonTargetUnavailable)
				continue
			}
			leaderID := squad.LeaderID
			leaderIDStr := uuidToString(leaderID)
			// A2A self-suppression: the author IS this squad's leader and its
			// most recent task on this issue was a leader/generic role (NOT a
			// fresh same-squad worker→leader handoff), so we do not re-fire the
			// leader from its own @mention. The outcome must reflect reality, not
			// assume success (MUL-4525): `deferred` only when a real non-terminal
			// task is still active (its reconcile covers this comment); a query
			// failure is a non-success internal_error, never a fabricated
			// deferred; otherwise nothing runs → self_trigger_suppressed.
			if authorType == "agent" && authorID == leaderIDStr &&
				h.shouldSuppressSquadLeaderSelfTrigger(ctx, issue.ID, leaderID, squad.ID) {
				active, activeErr := h.hasActiveTaskForIssueAndAgent(ctx, issue.ID, leaderID, opts.ThreadCommentID)
				status, reason := decideSuppressedLeaderOutcome(active, activeErr)
				addTarget(commentMentionTarget{TargetType: "squad", TargetID: m.ID, Status: status, ReasonCode: reason})
				continue
			}
			agent, ok := agentsByID[leaderIDStr]
			if !ok {
				blockTarget("squad", m.ID, ReasonTargetUnavailable)
				continue
			}
			// Private-leader gate first (enumeration-safe: a caller who cannot
			// invoke the leader never learns its archived/runtime state).
			if !invokeCtx.canInvoke(ctx, agent) {
				blockTarget("squad", m.ID, ReasonInvocationNotAllowed)
				continue
			}
			if agent.ArchivedAt.Valid {
				blockTarget("squad", m.ID, ReasonTargetUnavailable)
				continue
			}
			// Same shared verdict as the direct-agent branch below.
			if verdict, ok := readinessByAgentID[leaderIDStr]; ok && verdict.Blocked() {
				blockUnusableTarget("squad", m.ID, agent, verdict)
				continue
			}
			if opts.ThreadCommentID.Valid && pendingErr != nil {
				blockTarget("squad", m.ID, ReasonInternalError)
				continue
			}
			_, hasPending := pendingSlots[pendingSlotKey{agentID: leaderIDStr}]
			squadCopy := squad
			add(commentAgentTrigger{Agent: agent, Source: commentTriggerSourceMentionSquadLeader, Squad: &squadCopy, AlreadyPending: hasPending})
			addTarget(commentMentionTarget{TargetType: "squad", TargetID: m.ID, ExecAgentID: leaderIDStr})
			continue
		}
		if m.Type != "agent" && m.Type != "preset" {
			continue
		}
		if !pm.valid {
			// Untrusted comment text: MentionRe matches any hex/dash run, so a
			// malformed id must not reach the panicking Must* parser. A string
			// that is not a UUID at all cannot name an entity in ANY workspace,
			// so there is no existence to conceal here and the invoke-permission
			// code would be a false cause (MUL-5548): report the same
			// target_unavailable the squad path above already uses. Only the
			// well-formed-but-unresolved case below stays enumeration-safe.
			blockTarget("agent", m.ID, ReasonTargetUnavailable)
			continue
		}
		agentUUID := pm.id
		agentIDStr := pm.idStr
		presetTierName := ""
		presetFromAlias := false
		if m.Type == "preset" {
			if !presetsEnabled {
				blockTarget("agent", m.ID, ReasonInvocationNotAllowed)
				continue
			}
			row, ok := presetsByID[pm.idStr]
			if !ok || row.TierName == "" {
				blockTarget("agent", m.ID, ReasonInvocationNotAllowed)
				continue
			}
			agentUUID = row.AgentID
			agentIDStr = uuidToString(row.AgentID)
			presetTierName = row.TierName
		} else {
			// Legacy agent rows stay in place for existing task identity, but a
			// new mention of their id routes through the reviewed preset alias.
			// Resolve before the direct-agent lookup so the old row cannot shadow
			// its canonical agent+tier mapping.
			if aliasLookupErr != nil {
				blockTarget("agent", m.ID, ReasonInvocationNotAllowed)
				continue
			}
			if alias, ok := aliasesByLegacyID[pm.idStr]; ok {
				if alias.AliasCount > 1 {
					blockTarget("agent", m.ID, ReasonInvocationNotAllowed)
					continue
				}
				if alias.AliasCount == 1 {
					if alias.TierName == "" {
						blockTarget("agent", m.ID, ReasonTierUnavailable)
						continue
					}
					agentUUID = alias.CanonicalAgentID
					agentIDStr = uuidToString(alias.CanonicalAgentID)
					presetTierName = alias.TierName
					presetFromAlias = true
				}
			}
		}
		// Load the agent scoped to the current issue's workspace. Using the
		// bare GetAgent here would let a mention resolve to an agent in a
		// different workspace, and the visibility check below would then be
		// applied against the wrong workspace's roles (a workspace owner in
		// THIS workspace would pass the gate for a private agent that lives
		// in someone else's workspace).
		agent, ok := agentsByID[agentIDStr]
		if !ok {
			// Do not reveal whether the id exists outside this workspace.
			blockTarget("agent", m.ID, ReasonInvocationNotAllowed)
			continue
		}
		// Private-agent gate first, before any archived/runtime state is read.
		if !invokeCtx.canInvoke(ctx, agent) {
			blockTarget("agent", m.ID, ReasonInvocationNotAllowed)
			continue
		}
		if agent.ArchivedAt.Valid {
			blockTarget("agent", m.ID, ReasonTargetUnavailable)
			continue
		}
		// One readiness verdict for every admission path (service.AgentReadiness).
		// Only a BLOCKED verdict refuses the mention: an unbound agent has no
		// machine to bring back (MUL-5559), and a machine whose CLI cannot run
		// will not start doing so on its own (MUL-6164). A merely offline
		// runtime keeps queueing — that wait ends by itself when the machine
		// returns, and taking it away would remove a behaviour people rely on.
		if verdict, ok := readinessByAgentID[agentIDStr]; ok && verdict.Blocked() {
			blockUnusableTarget("agent", m.ID, agent, verdict)
			continue
		}
		if authorType == "agent" && authorID == agentIDStr && opts.AuthoringTaskID.Valid {
			sourceTask, err := getAuthoringTask()
			if err != nil {
				blockTarget("agent", m.ID, ReasonInternalError)
				continue
			}
			// Compare the exact authoring task, never the assignee or latest
			// run: the same agent may be notifying this issue from another.
			// Terminal source tasks still match when completion replays a comment.
			if sourceTask.AgentID == agent.ID && sourceTask.IssueID == issue.ID {
				active, activeErr := h.hasActiveTaskForIssueAndAgent(ctx, issue.ID, agent.ID, opts.ThreadCommentID)
				status, reason := decideSuppressedLeaderOutcome(active, activeErr)
				addTarget(commentMentionTarget{TargetType: "agent", TargetID: m.ID, Status: status, ReasonCode: reason})
				continue
			}
		}
		tierName := presetTierName
		tierID := pgtype.UUID{}
		// M-359: the `@agent#tier` suffix rides the mention label (the wire
		// stays `mention://agent/<uuid>`). Split at the last `#` and validate
		// here so both preview and submit surface tier_unavailable for a
		// name that matches nothing usable — instead of silently running
		// the plain resolver.
		if _, tier, hasTier := util.SplitTierSuffix(m.Label); hasTier && m.Type == "agent" && !strings.EqualFold(strings.TrimSpace(m.Label), agent.Name) {
			tierName = tier
			// A typed suffix is a client pick, even on a retired-agent alias:
			// it must go through the Role guard like any other @Role#tier.
			presetFromAlias = false
		}
		if tierName != "" {
			ck := explicitTierCacheKey{agentID: agentIDStr, tierName: tierName, aliasDerived: presetFromAlias}
			cv, cached := explicitTierCache[ck]
			if !cached {
				cv.tierID, cv.err = h.resolveExplicitTierID(ctx, issue, agent, tierName, requester, presetFromAlias)
				explicitTierCache[ck] = cv
			}
			if cv.err != nil {
				blockTarget("agent", m.ID, ReasonTierUnavailable)
				continue
			}
			tierID = cv.tierID
		}
		// The pending slot is per (issue, agent, tier): a tiered trigger
		// only coalesces with its own tier's pending row.
		if opts.ThreadCommentID.Valid && pendingErr != nil {
			blockTarget("agent", m.ID, ReasonInternalError)
			continue
		}
		_, hasPending := pendingSlots[pendingSlotKey{agentID: agentIDStr, tierID: uuidToString(tierID)}]
		var squad *db.Squad
		if assignedSquad != nil && assignedSquad.LeaderID == agentUUID {
			squadCopy := *assignedSquad
			squad = &squadCopy
		}
		if squad != nil && authorType == "agent" && authorID == agentIDStr {
			suppress := h.shouldSuppressSquadLeaderSelfTrigger(ctx, issue.ID, agentUUID, squad.ID)
			if opts.AuthoringTaskID.Valid {
				task, err := getAuthoringTask()
				if err != nil || task.AgentID != agentUUID {
					blockTarget("agent", m.ID, ReasonInternalError)
					continue
				}
				// Trusted same-issue self-mentions are suppressed above.
				// Cross-issue handoffs remain eligible for the leader role.
				suppress = task.IssueID == issue.ID && (task.IsLeaderTask || task.SquadID != squad.ID)
			}
			if suppress {
				active, activeErr := h.hasActiveTaskForIssueAndAgent(ctx, issue.ID, agentUUID, opts.ThreadCommentID)
				status, reason := decideSuppressedLeaderOutcome(active, activeErr)
				addTarget(commentMentionTarget{TargetType: "agent", TargetID: m.ID, Status: status, ReasonCode: reason})
				continue
			}
		}
		add(commentAgentTrigger{Agent: agent, Source: commentTriggerSourceMentionAgent, Squad: squad, AlreadyPending: hasPending, TierName: tierName, TierID: tierID, Requester: requester})
		addTarget(commentMentionTarget{TargetType: "agent", TargetID: m.ID, ExecAgentID: agentIDStr, ExecTierID: uuidToString(tierID)})
	}
	return triggers, targets
}
