package service

// M-695: tier failover on a provider refusal.
//
// Before this, a quota/capacity failure only armed a cooldown; the run was
// lost and nothing re-dispatched it. The next trigger — often days later —
// resolved the agent's tiers again and, with the cooled member's window long
// expired, picked the same exhausted provider. A Role could sit idle through a
// whole weekly window with a healthy second tier selected (M-175).
//
// Now one failure hands the work to the next eligible tier, once per failure,
// through the ordinary resolver. The chain cannot loop: every replacement cools
// the member it just failed on, and the resolver refuses a tier set with no
// eligible member left (errNoTierCapacity), which ends the chain.

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/dbid"
	"github.com/multica-ai/multica/server/pkg/protocol"
	"github.com/multica-ai/multica/server/pkg/taskfailure"
)

// DefaultTierFailoverMaxAttempts bounds one auto-tier chain (M-919, Owner
// decision 01a26f7f-871a-721b-a13a-2217a5ba4821): a turn is tried on at most
// five tier members before the last failure becomes terminal, with one summary
// naming every tried tier instead of an endless silent chain of replacements.
const DefaultTierFailoverMaxAttempts = 5

// tierFailoverMaxAttemptsEnv overrides the chain bound without a code change.
// A value below 1 falls back to the default: zero attempts would mean a tier
// failure never reaches a provider at all.
const tierFailoverMaxAttemptsEnv = "MULTICA_TIER_FAILOVER_MAX_ATTEMPTS"

// TierFailoverMaxAttempts is the effective chain bound, exported for the wire
// shape the UI reads.
func TierFailoverMaxAttempts() int { return tierFailoverMaxAttempts() }

func tierFailoverMaxAttempts() int {
	raw := strings.TrimSpace(os.Getenv(tierFailoverMaxAttemptsEnv))
	if raw == "" {
		return DefaultTierFailoverMaxAttempts
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < 1 {
		return DefaultTierFailoverMaxAttempts
	}
	return n
}

// failoverChainHop is one superseded attempt in a chain: which run, on which
// tier member, and why it was left behind. It is the structured form of the
// chain the UI lists on the terminal card and in Execution history.
//
// Attempt is the 1-based position of that attempt in the chain, so a reader
// never has to count rows to know "attempt 3 of 5".
type failoverChainHop struct {
	TaskID string `json:"task_id,omitempty"`
	TierID string `json:"tier_id,omitempty"`
	// MemberID is the tier member the attempt ran on (M-1079). Empty for a
	// legacy memberless run, which excludes by tier instead.
	MemberID  string `json:"member_id,omitempty"`
	TierName  string `json:"tier_name,omitempty"`
	RuntimeID string `json:"runtime_id,omitempty"`
	Reason    string `json:"reason,omitempty"`
	Attempt   int    `json:"attempt,omitempty"`
}

// failoverChain is the metadata a chain carries across hops (M-919). It rides
// the task's prompt context, so no schema change is needed and every consumer
// (serializer, UI, next hop) reads the same record.
type failoverChain struct {
	RootTaskID string             `json:"failover_root_task_id,omitempty"`
	Attempt    int                `json:"failover_attempt,omitempty"`
	History    []failoverChainHop `json:"failover_history,omitempty"`
}

// failoverChainFromContext reads the chain off a task's JSONB context. A task
// outside a chain (the common case) reads as the zero value.
func failoverChainFromContext(raw []byte) failoverChain {
	var chain failoverChain
	if len(raw) == 0 {
		return chain
	}
	_ = json.Unmarshal(raw, &chain)
	return chain
}

// selectionRefusalCooldown reports whether a refusal is a tier-selection
// failure that should cool its member (M-919): auth/access and upstream
// server errors only when the run produced nothing at all. After real output
// they are about the work, not the provider.
func selectionRefusalCooldown(failureReason string, zeroOutput bool) bool {
	if !zeroOutput {
		return false
	}
	return failureReason == taskfailure.ReasonAgentProviderAuthOrAccess.String() ||
		failureReason == taskfailure.ReasonAgentProviderServerError.String()
}

// failoverExcludeSets builds the M-1079 exclusion sets from a chain's hops:
// a hop with a member excludes only that member (healthy siblings on the
// same tier stay eligible); a hop without one (legacy memberless) excludes
// the whole tier.
func failoverExcludeSets(hops []failoverChainHop) (tierIDs, memberIDs map[string]bool) {
	tierIDs = map[string]bool{}
	memberIDs = map[string]bool{}
	for _, hop := range hops {
		if hop.MemberID != "" {
			memberIDs[hop.MemberID] = true
		} else if hop.TierID != "" {
			tierIDs[hop.TierID] = true
		}
	}
	return tierIDs, memberIDs
}

// applyFailoverHistoryExclusions arms a resolution override with the
// exclusion sets rebuilt from a failover replacement task's own chain
// history (M-1079). Used by the restamp and stale-move re-resolve paths so
// a parked/moved replacement can never land back on a member an earlier
// hop already failed on. A non-replacement task is left untouched.
func applyFailoverHistoryExclusions(override *TierTriggerOverride, task db.AgentTaskQueue) {
	if !isFailoverReplacementTask(task) {
		return
	}
	chain := failoverChainFromContext(task.Context)
	override.ExcludeTierIDs, override.ExcludeMemberIDs = failoverExcludeSets(chain.History)
}

// failoverSupersededByID reads the id of the run that replaced a superseded
// attempt (M-919). Empty for any other task.
func failoverSupersededByID(raw []byte) string {
	if len(raw) == 0 {
		return ""
	}
	var carrier struct {
		ID string `json:"failover_superseded_by_task_id"`
	}
	if err := json.Unmarshal(raw, &carrier); err != nil {
		return ""
	}
	return carrier.ID
}

// withFailoverSuperseded returns the task context carrying the superseded
// marker for replacementID. It mirrors the DAO's SetTaskFailoverSupersededBy
// on the in-memory row so a failure event published in the same tick already
// names the successor.
func withFailoverSuperseded(raw []byte, replacementID string) []byte {
	if replacementID == "" {
		return raw
	}
	merged := map[string]any{}
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &merged)
	}
	merged["failover_superseded_by_task_id"] = replacementID
	out, err := json.Marshal(merged)
	if err != nil {
		return raw
	}
	return out
}

// tierFailoverEligible is the decision table for handing a failed run to the
// agent's next tier. It is pure so every guard is testable without a database.
//
// Only an auto-resolved tier run fails over:
//   - an explicit `@agent#tier` pick is the sender's instruction, never a
//     fallback (M-359);
//   - a plain Agent has no tier to fall back to;
//   - a chat turn has its own retry/error surface, and re-running it outside
//     that surface would double-speak in the transcript;
//   - an autopilot run is scheduled by its own rule, not by the issue's queue;
//   - a reason outside the two provider refusals, the three runtime-down
//     reasons, or a wasted silent stop (which is a provider refusal over a
//     transport that swallows the 429) is about the work, not the provider,
//     so another tier would fail the same way;
//   - retried is true when the auto-retry path already produced a child — two
//     successors for one failure would double the work.
func tierFailoverEligible(task db.AgentTaskQueue, failureReason string, retried, idleWatchdogWasted, zeroOutput bool) bool {
	if retried {
		return false
	}
	// M-919: a refusal that happened during tier selection — before the run
	// produced any tool call or output — is a provider property, not the
	// work's. Auth/access and upstream-server refusals join the failover set
	// only in that zero-output shape: the same reasons after real work mean
	// the turn genuinely failed, and another tier would fail it the same way.
	selectionRefusal := zeroOutput && (failureReason == taskfailure.ReasonAgentProviderAuthOrAccess.String() ||
		failureReason == taskfailure.ReasonAgentProviderServerError.String() ||
		failureReason == taskfailure.ReasonAgentProviderNetwork.String())
	if !tierResettingReasons[failureReason] && !tierRuntimeDownReasons[failureReason] && !idleWatchdogWasted &&
		!tierCooldownReasons[failureReason] && !selectionRefusal {
		return false
	}
	if !task.TierID.Valid || task.TierExplicit {
		return false
	}
	// M-1089 3a: autopilot runs may fail over (handled by failoverAutopilotTierRun).
	if task.AutopilotRunID.Valid {
		return true
	}
	// M-1089 3b: chat runs fail over only on zero output (no double-speak).
	if task.ChatSessionID.Valid {
		if !zeroOutput {
			return false
		}
		return true
	}
	return true
}

// failoverTierRun enqueues one replacement run for a failed auto-resolved tier
// run, through the same resolver a trigger uses: the member that just failed is
// cooling, so it is skipped and the next eligible tier (or member) is stamped.
//
// It reports whether a replacement was enqueued. Callers suppress the failure's
// system comment and failure broadcast on true, so a successful failover moves
// the work silently instead of flooding the issue with a red error for a run
// that already has a successor (M-914).
//
// The replacement keeps the issue, the trigger comment, the coalesced comments
// and the originator, so it is the same turn of work continued on another
// provider rather than a new request.
//
// M-699: when the failed run was fired by a wakeup, its prompt context is the
// wakeup, not the trigger comment — the instruction and trigger facts live in
// handoff_note and context.wakeup_evidence. Both are carried over, or the next
// tier would not know what it was woken to do. The wakeup's *identity*
// (wakeup_id, wakeup_revision) is deliberately not copied: this replacement is
// not another fire of the rule. A row that claims to be one is refused once
// the rule is disabled (CheckClaim and ClaimAgentTask both gate on
// disabled_at), is cancelled as an unstarted wakeup run by Disable or an issue
// close, and would absorb the next fire's inputs through JoinWaitingWakeups
// instead of letting the rule start its own run. That is why the auto-retry
// path's verbatim context clone (CreateRetryTask) is not reused here: it
// copies the identity too, which is exactly what breaks this case.
//
// Every exit is best-effort: the failed task's own status is already committed,
// and a failover that cannot be enqueued must never turn that into an error.
// The returned string is the replacement task id ("" when none was
// enqueued). Callers use it to stamp the failed row as superseded before the
// failure event goes out, so a live client never flashes the red card for an
// attempt that already has a successor.
func (s *TaskService) failoverTierRun(ctx context.Context, failed db.AgentTaskQueue, failureReason string, ev turnInterruptedEvidence) (string, bool) {
	if !failed.IssueID.Valid {
		return "", false
	}
	agent, err := s.Queries.GetAgent(ctx, failed.AgentID)
	if err != nil {
		slog.Warn("tier failover: load agent failed",
			"task_id", util.UUIDToString(failed.ID), "error", err)
		return "", false
	}
	issue, err := s.Queries.GetIssue(ctx, failed.IssueID)
	if err != nil {
		slog.Warn("tier failover: load issue failed",
			"task_id", util.UUIDToString(failed.ID), "error", err)
		return "", false
	}
	// A run only ever acts inside its own workspace; a mismatch means the row
	// was moved or the ids are stale, and either way there is nothing to retry.
	if issue.WorkspaceID != agent.WorkspaceID {
		return "", false
	}

	// M-919: the chain bound. failover_attempt counts the attempts already
	// made in this turn (1 for the original run). A row already at the bound
	// ends terminally instead of handing the work to yet another member.
	chain := failoverChainFromContext(failed.Context)
	attempt := chain.Attempt
	if attempt < 1 {
		attempt = 1
	}
	maxAttempts := tierFailoverMaxAttempts()
	if attempt >= maxAttempts {
		slog.Info("tier failover skipped: attempt chain exhausted",
			"task_id", util.UUIDToString(failed.ID),
			"issue_id", util.UUIDToString(failed.IssueID),
			"failover_attempt", attempt,
			"max_attempts", maxAttempts,
			"failure_reason", failureReason,
		)
		return "", false
	}

	// The bound. The resolver is the single authority on which tier members are
	// eligible (enabled, online, not cooling, with a free slot), so asking it
	// before enqueueing is what makes "no eligible member → no new run" exact:
	// it reports errNoTierCapacity once the whole selected set is cooling.
	//
	// M-914: a momentarily full set is backpressure, not the end of the chain.
	// When every remaining non-cooling auto tier is only busy, the enqueue
	// below still inserts a tier_parked=true replacement that takes the next
	// freed slot instead of dropping the turn. Only a set with no healthy
	// tier left (all cooling/offline/disabled) skips.
	//
	// M-1079: exclusion sets cover every earlier hop plus the run that just
	// failed, so the replacement can never re-pick a failed member — cloud
	// members were already invisible via their cooldown, but a local member
	// (which arms no cooldown) must be excluded explicitly.
	excludeTierIDs, excludeMemberIDs := failoverExcludeSets(chain.History)
	if failed.TierMemberID.Valid {
		excludeMemberIDs[util.UUIDToString(failed.TierMemberID)] = true
	} else if failed.TierID.Valid {
		excludeTierIDs[util.UUIDToString(failed.TierID)] = true
	}
	// M-1244: a prompt-policy refusal is a property of the Freebuff
	// provider, not of one tier. After the 3-attempt budget is spent, drop
	// every member that lives on a Freebuff Desktop runtime so failover
	// cannot land on another *[freebuff] tier on the same runtime.
	if failureReason == taskfailure.ReasonPromptPolicyRefused.String() {
		fbTiers, fbMembers := s.freebuffFailoverExclusions(ctx, agent)
		for id := range fbTiers {
			excludeTierIDs[id] = true
		}
		for id := range fbMembers {
			excludeMemberIDs[id] = true
		}
	}
	exclusions := TierTriggerOverride{
		ExcludeTierIDs:   excludeTierIDs,
		ExcludeMemberIDs: excludeMemberIDs,
	}
	if rerr := s.resolveFailoverTier(ctx, agent, issue, failed.TriggerCommentID, failed.OriginatorUserID, exclusions); rerr != nil {
		if !errors.Is(rerr, errNoTierCapacity) {
			slog.Warn("tier failover: resolve next tier failed",
				"task_id", util.UUIDToString(failed.ID), "error", rerr)
			return "", false
		}
		if !s.hasParkableFailoverTier(ctx, agent, issue, exclusions) {
			slog.Info("tier failover skipped: no eligible tier member",
				"task_id", util.UUIDToString(failed.ID),
				"issue_id", util.UUIDToString(failed.IssueID),
				"agent_id", util.UUIDToString(failed.AgentID),
				"failure_reason", failureReason,
			)
			return "", false
		}
		slog.Info("tier failover parking: no free slot, enqueueing parked replacement",
			"task_id", util.UUIDToString(failed.ID),
			"issue_id", util.UUIDToString(failed.IssueID),
			"agent_id", util.UUIDToString(failed.AgentID),
			"failure_reason", failureReason,
		)
	}

	// Someone or something may already have queued this turn's successor (a
	// comment arrived while the run was failing, an operator reran it). The
	// replacement would only duplicate that run.
	if successor, herr := hasRunnableSuccessor(ctx, s.Queries, failed); herr != nil {
		slog.Warn("tier failover: successor check failed",
			"task_id", util.UUIDToString(failed.ID), "error", herr)
		return "", false
	} else if successor {
		slog.Info("tier failover skipped: a successor is already pending",
			"task_id", util.UUIDToString(failed.ID),
			"issue_id", util.UUIDToString(failed.IssueID),
		)
		return "", false
	}

	// M-699: a wakeup-fired run's prompt is its wakeup note, not the trigger
	// comment. Carry the rendered note and the structured facts, minus the
	// wakeup identity (see the doc comment).
	handoffNote, extraContext := failoverInheritedWakeupContext(failed)

	// M-853: stamp where this replacement came from so the UI can explain the
	// switch ("switched from X: quota / runtime down"). The failed member's
	// tier name is loaded best-effort; an empty name degrades to the tier id.
	tierName := ""
	if failed.TierID.Valid {
		if mt, err := s.Queries.GetModelTierInWorkspace(ctx, db.GetModelTierInWorkspaceParams{
			ID:          failed.TierID,
			WorkspaceID: agent.WorkspaceID,
		}); err == nil {
			tierName = mt.Name
		}
	}
	failoverFrom := map[string]any{
		"tier_id":    util.UUIDToString(failed.TierID),
		"tier_name":  tierName,
		"runtime_id": util.UUIDToString(failed.RuntimeID),
		"reason":     failureReason,
	}
	merged := map[string]any{}
	if len(extraContext) > 0 {
		_ = json.Unmarshal(extraContext, &merged)
	}
	if _, ok := merged["failover_of_task_id"]; !ok {
		merged["failover_of_task_id"] = util.UUIDToString(failed.ID)
	}
	merged["failover_from"] = failoverFrom
	// M-919: carry the chain across hops. The root is the first failed run of
	// this turn, preserved verbatim so every attempt can be grouped under it;
	// the replacement is attempt+1; and the hop just taken is appended to the
	// history so the terminal card can name every tier that was tried.
	rootTaskID := chain.RootTaskID
	if rootTaskID == "" {
		rootTaskID = util.UUIDToString(failed.ID)
	}
	hop := failoverChainHop{
		TaskID:    util.UUIDToString(failed.ID),
		TierID:    util.UUIDToString(failed.TierID),
		MemberID:  util.UUIDToString(failed.TierMemberID),
		TierName:  tierName,
		RuntimeID: util.UUIDToString(failed.RuntimeID),
		Reason:    failureReason,
		Attempt:   attempt,
	}
	merged["failover_root_task_id"] = rootTaskID
	merged["failover_attempt"] = attempt + 1
	merged["failover_history"] = append(append([]failoverChainHop(nil), chain.History...), hop)
	// M-1100: a mid-tool interrupted turn carries its unfinished calls
	// into the replacement context as a reconciliation note; a
	// zero-output interrupt fails over clean.
	applyTurnInterruptedEvidence(merged, failureReason, ev)
	if b, err := json.Marshal(merged); err == nil {
		extraContext = b
	}

	// M-914: a comment-triggered run is a conversation the person started, so
	// the replacement keeps the Named origin and stays admissible on a
	// blocked issue. A derived run keeps OriginDerived and is still refused
	// there. Either way the guard inside the enqueue below stays authoritative.
	origin := OriginDerived
	if failed.TriggerCommentID.Valid || len(failed.CoalescedCommentIds) > 0 {
		origin = OriginNamed
	}
	// M-935: a failover replacement goes through the cost ladder, never
	// warm affinity back to the member it just failed on.
	// M-1079: the same exclusion sets that gated resolveFailoverTier ride
	// the enqueue override, so thread preference and every later
	// re-resolution of the replacement see them too.
	failoverOverride := TierTriggerOverride{
		SkipWarmAffinity: true,
		SkipEnqueueDedup: true,
		ExcludeTierIDs:   excludeTierIDs,
		ExcludeMemberIDs: excludeMemberIDs,
		SkipBlockerGuard: true,
		ExtraContext:     extraContext,
	}
	if failed.TriggerCommentID.Valid {
		failoverOverride.ThreadCommentID = failed.TriggerCommentID
	}
	var replacement db.AgentTaskQueue
	if failed.AgentID != issue.AssigneeID {
		// M-1089 1b: enqueue for the failed (mentioned) agent, not the issue
		// assignee.
		replacement, err = s.enqueueMentionTaskWithCommentPlanAndOverride(
			ctx,
			issue,
			failed.AgentID,
			failed.TriggerCommentID,
			failed.CoalescedCommentIds,
			false,         // isLeader
			pgtype.UUID{}, // squadID
			false,         // forceFreshSession
			handoffNote,
			failed.OriginatorUserID,
			pgtype.UUID{}, // rerunOfTaskID
			origin,
			false, // freshRerun
			false, // workflowHandoff
			false, // wasCorrected
			failoverOverride,
			nil,
		)
	} else {
		replacement, err = s.enqueueIssueTaskWithCommentPlanAndOverride(
			ctx,
			issue,
			failed.TriggerCommentID,
			failed.CoalescedCommentIds,
			false, // forceFreshSession: the new tier has no session to resume
			handoffNote,
			failed.OriginatorUserID,
			pgtype.UUID{},        // rerunOfTaskID: a failover is not a manual rerun
			pgtype.Timestamptz{}, // fireAt: dispatch now
			origin,
			false, // freshRerun
			false, // wasCorrected
			failoverOverride,
			extraContext,
			false, // workflowHandoff: tier failover is not a workflow handoff
			nil,
		)
	}
	if err != nil {
		switch {
		case errors.Is(err, errNoTierCapacity),
			errors.Is(err, ErrIssueInTriage),
			errors.Is(err, ErrIssueHasBlockers),
			errors.Is(err, ErrDuplicatePendingTask):
			// Expected outcomes, each already logged where it is decided.
			// ErrIssueHasBlockers only survives the Named preservation above
			// for derived runs, which stay refused there by design.
			slog.Info("tier failover not enqueued",
				"task_id", util.UUIDToString(failed.ID),
				"error", err,
			)
		default:
			slog.Warn("tier failover: enqueue failed",
				"task_id", util.UUIDToString(failed.ID),
				"issue_id", util.UUIDToString(failed.IssueID),
				"error", err,
			)
		}
		return "", false
	}

	// M-919: mark the attempt as superseded by the replacement it just
	// produced. The stamp is best-effort — the replacement is already queued,
	// and a failed stamp only means the timeline falls back to the older
	// retry_pending suppression instead of the superseded-id fold.
	replacementID := util.UUIDToString(replacement.ID)
	if err := s.Queries.SetTaskFailoverSupersededBy(ctx, db.SetTaskFailoverSupersededByParams{
		SupersededBy: replacementID,
		ID:           failed.ID,
	}); err != nil {
		slog.Warn("tier failover: stamp superseded-by failed",
			"task_id", util.UUIDToString(failed.ID),
			"replacement_task_id", replacementID,
			"error", err,
		)
	}

	slog.Info("tier failover enqueued",
		"failed_task_id", util.UUIDToString(failed.ID),
		"failover_attempt", attempt+1,
		"max_attempts", maxAttempts,
		"replacement_task_id", util.UUIDToString(replacement.ID),
		"issue_id", util.UUIDToString(failed.IssueID),
		"agent_id", util.UUIDToString(failed.AgentID),
		"failed_tier_id", util.UUIDToString(failed.TierID),
		"replacement_tier_id", util.UUIDToString(replacement.TierID),
		"replacement_member_id", util.UUIDToString(replacement.TierMemberID),
		"failure_reason", failureReason,
	)
	return replacementID, true
}

// resolveFailoverTier asks the same decision point the replacement enqueue
// uses whether an eligible tier member remains, and reports errNoTierCapacity
// when none does. A Role's tiers come from the role-keyed index (M-499), not
// agent_tier, so resolving it through the use_tiers-only resolver would always
// look empty and silently disable failover for exactly the Role runs the
// feature exists for. The trigger comment carries the M-662 soft thread
// preference, so the check sees the tier the enqueue would actually pick.
// M-935: failover never affinity-sticks back to the just-failed member.
func (s *TaskService) resolveFailoverTier(ctx context.Context, agent db.Agent, issue db.Issue, triggerCommentID, requester pgtype.UUID, exclusions TierTriggerOverride) error {
	override := s.withRoleThreadTierPreference(ctx, agent, triggerCommentID, TierTriggerOverride{
		SkipWarmAffinity: true,
		ExcludeTierIDs:   exclusions.ExcludeTierIDs,
		ExcludeMemberIDs: exclusions.ExcludeMemberIDs,
	})
	if !override.ThreadCommentID.Valid && triggerCommentID.Valid {
		override.ThreadCommentID = triggerCommentID
	}
	// queuedOnly is the resolver's "no member has capacity": the enqueue would
	// still insert a parked row, which is not a replacement run.
	_, _, queuedOnly, err := s.applyTierResolutionWithOverride(ctx, agent, issue.ID, issue.Properties, override, requester)
	if err != nil {
		return err
	}
	if queuedOnly {
		return errNoTierCapacity
	}
	return nil
}

// hasParkableFailoverTier reports whether the agent/Role has at least one
// enabled, non-cooling auto tier whose runtime is claimable (M-914). Slot
// occupancy is deliberately ignored: a tier that is only busy takes the
// parked replacement as soon as a slot frees, while a set where every tier is
// cooling, offline or disabled has nothing to park onto.
//
// It mirrors the candidate enumeration of the two auto resolvers (agent
// selections in resolveAgentTierForIssue, the role-keyed index in
// resolveRoleTier) without the capacity check, so the park decision and the
// enqueue agree on which tiers exist.
func (s *TaskService) hasParkableFailoverTier(ctx context.Context, agent db.Agent, issue db.Issue, exclusions TierTriggerOverride) bool {
	var candidates []db.ModelTier
	if roleRunEnabled(ctx, s, agent) {
		roleKey := ""
		if agent.TierRole.Valid {
			roleKey = normalizeTierRole(agent.TierRole.String)
		}
		if !tierRoleKeyPattern.MatchString(roleKey) {
			return false
		}
		tiers, _, _, err := s.roleTierCandidates(ctx, agent.WorkspaceID, roleKey)
		if err != nil || len(tiers) == 0 {
			return false
		}
		candidates = tiers
	} else {
		if !agent.UseTiers {
			return false
		}
		role := tierAgentRole(agent)
		selections, err := s.Queries.ListAgentTiersForRole(ctx, db.ListAgentTiersForRoleParams{
			AgentID: agent.ID,
			Role:    role,
		})
		if err != nil {
			return false
		}
		roleConfig := s.tierRoleConfig(ctx, selections, role)
		for _, sel := range selections {
			if !sel.Enabled || sel.ManualOnly {
				continue
			}
			if role == "" {
				if !sel.AutoPick {
					continue
				}
			} else if setting, ok := roleConfig[util.UUIDToString(sel.ID)]; !ok || !setting.autoPick {
				continue
			}
			candidates = append(candidates, sel)
		}
	}
	if len(candidates) == 0 {
		return false
	}
	membersByTier, runtimes := s.batchTierMembersAndRuntimes(ctx, candidates)
	// M-1079: an excluded member/tier must not look parkable — a
	// non-cooling local member would otherwise park a replacement that
	// restamp can only ever resolve back onto the failed member.
	candidates, membersByTier = filterExcludedTierMembers(exclusions, candidates, membersByTier)
	now := time.Now()
	for _, t := range candidates {
		if t.ManualOnly {
			continue
		}
		members := membersByTier[util.UUIDToString(t.ID)]
		if len(members) == 0 {
			if tierCoolingDown(t.CooldownUntil, now) {
				continue
			}
			if !t.RuntimeID.Valid {
				continue
			}
			if rt, ok := runtimes[util.UUIDToString(t.RuntimeID)]; ok && isRuntimeClaimable(rt) {
				return true
			}
			continue
		}
		for _, m := range members {
			if !m.Enabled || tierCoolingDown(m.CooldownUntil, now) || !m.RuntimeID.Valid {
				continue
			}
			if rt, ok := runtimes[util.UUIDToString(m.RuntimeID)]; ok && isRuntimeClaimable(rt) {
				return true
			}
		}
	}
	return false
}

// turnInterruptedEvidence carries what the failed run proved about a turn
// interrupted by a process exit (M-1100): the prior session id and the
// tool calls still unfinished when the process died. Empty for every
// other failure shape.
type turnInterruptedEvidence struct {
	SessionID           string
	UnfinishedToolCalls []string
	// ZeroOutput is the caller's proven zero-output verdict
	// (noToolCallsStarted && OutputBytes <= 0). Only a proven
	// zero-output interrupt with no unfinished calls fails over clean:
	// a completed-tool crash, partial streamed output, a sweeper row, or
	// a pre-upgrade daemon's bare report cannot prove nothing ran, so
	// they still get the reconciliation note.
	ZeroOutput bool
}

// applyTurnInterruptedEvidence stamps the reconciliation keys into a
// failover replacement's context. Only a turn_interrupted failure with
// unfinished tool calls gets the note — a zero-output interrupt has no
// side effects to reconcile and fails over clean. The note is rendered
// into the replacement's prompt by the daemon (ClaimTask →
// reconciliation_note → perTurnContextBlocks); ClaimTask also reads the
// unfinished list/session only through this note, so the note text must
// name them itself.
func applyTurnInterruptedEvidence(merged map[string]any, failureReason string, ev turnInterruptedEvidence) {
	if failureReason != taskfailure.ReasonAgentTurnInterrupted.String() {
		return
	}
	if ev.ZeroOutput && len(ev.UnfinishedToolCalls) == 0 {
		return
	}
	var b strings.Builder
	b.WriteString("The previous turn was interrupted by a DSH process exit")
	if ev.SessionID != "" {
		b.WriteString(" (prior session " + ev.SessionID + ")")
	}
	if len(ev.UnfinishedToolCalls) > 0 {
		b.WriteString(". Unfinished tool calls have unknown outcomes: " + strings.Join(ev.UnfinishedToolCalls, ", ") + ". Verify the state of these calls before repeating any side-effecting operation; do not assume they did or did not run.")
		merged["unfinished_tool_calls"] = append([]string(nil), ev.UnfinishedToolCalls...)
	} else {
		// No unfinished calls were *reported*, but the interrupt was not
		// proven zero-output: completed tool calls or partial output may
		// already have taken effect before the exit.
		b.WriteString(". Prior tool calls or partial output may have occurred before the exit, with unknown outcomes. Verify state before repeating any side-effecting operation; do not assume earlier work did or did not run.")
	}
	merged["reconciliation_note"] = b.String()
	merged["unknown_outcomes"] = true
	if ev.SessionID != "" {
		merged["interrupted_session_id"] = ev.SessionID
	}
}

// buildFailoverChainContext merges failover chain metadata (root task id,
// next attempt number, history hop, and failover_from summary) into baseCtx.
func (s *TaskService) buildFailoverChainContext(ctx context.Context, agent db.Agent, failed db.AgentTaskQueue, failureReason string, chain failoverChain, attempt int, baseCtx []byte, ev turnInterruptedEvidence) []byte {
	tierName := ""
	if failed.TierID.Valid {
		if mt, err := s.Queries.GetModelTierInWorkspace(ctx, db.GetModelTierInWorkspaceParams{
			ID:          failed.TierID,
			WorkspaceID: agent.WorkspaceID,
		}); err == nil {
			tierName = mt.Name
		}
	}
	failoverFrom := map[string]any{
		"tier_id":    util.UUIDToString(failed.TierID),
		"tier_name":  tierName,
		"runtime_id": util.UUIDToString(failed.RuntimeID),
		"reason":     failureReason,
	}
	merged := map[string]any{}
	if len(baseCtx) > 0 {
		_ = json.Unmarshal(baseCtx, &merged)
	}
	if _, ok := merged["failover_of_task_id"]; !ok {
		merged["failover_of_task_id"] = util.UUIDToString(failed.ID)
	}
	merged["failover_from"] = failoverFrom
	rootTaskID := chain.RootTaskID
	if rootTaskID == "" {
		rootTaskID = util.UUIDToString(failed.ID)
	}
	hop := failoverChainHop{
		TaskID:    util.UUIDToString(failed.ID),
		TierID:    util.UUIDToString(failed.TierID),
		MemberID:  util.UUIDToString(failed.TierMemberID),
		TierName:  tierName,
		RuntimeID: util.UUIDToString(failed.RuntimeID),
		Reason:    failureReason,
		Attempt:   attempt,
	}
	merged["failover_root_task_id"] = rootTaskID
	merged["failover_attempt"] = attempt + 1
	merged["failover_history"] = append(append([]failoverChainHop(nil), chain.History...), hop)
	applyTurnInterruptedEvidence(merged, failureReason, ev)
	if b, err := json.Marshal(merged); err == nil {
		return b
	}
	return baseCtx
}

// failoverAutopilotTierRun enqueues a replacement autopilot task on the next
// eligible tier (M-1089 3a). Returns replacement task id and ok.
func (s *TaskService) failoverAutopilotTierRun(ctx context.Context, failed db.AgentTaskQueue, failureReason string, ev turnInterruptedEvidence) (string, bool) {
	if !failed.AutopilotRunID.Valid {
		return "", false
	}
	agent, err := s.Queries.GetAgent(ctx, failed.AgentID)
	if err != nil {
		return "", false
	}
	run, err := s.Queries.GetAutopilotRun(ctx, failed.AutopilotRunID)
	if err != nil {
		return "", false
	}
	// chain bound
	chain := failoverChainFromContext(failed.Context)
	attempt := chain.Attempt
	if attempt < 1 {
		attempt = 1
	}
	if attempt >= tierFailoverMaxAttempts() {
		return "", false
	}
	excludeTierIDs, excludeMemberIDs := failoverExcludeSets(chain.History)
	if failed.TierMemberID.Valid {
		excludeMemberIDs[util.UUIDToString(failed.TierMemberID)] = true
	} else if failed.TierID.Valid {
		excludeTierIDs[util.UUIDToString(failed.TierID)] = true
	}
	if failureReason == taskfailure.ReasonPromptPolicyRefused.String() {
		if ag, aerr := s.Queries.GetAgent(ctx, failed.AgentID); aerr == nil {
			fbTiers, fbMembers := s.freebuffFailoverExclusions(ctx, ag)
			for id := range fbTiers {
				excludeTierIDs[id] = true
			}
			for id := range fbMembers {
				excludeMemberIDs[id] = true
			}
		}
	}
	override := TierTriggerOverride{
		SkipWarmAffinity: true,
		SkipEnqueueDedup: true,
		ExcludeTierIDs:   excludeTierIDs,
		ExcludeMemberIDs: excludeMemberIDs,
		SkipBlockerGuard: true,
	}
	tierRes, tierParked, tierQueuedOnly, tierErr := s.applyTierResolutionWithOverride(ctx, agent, pgtype.UUID{}, nil, override, failed.OriginatorUserID)
	if tierErr != nil {
		return "", false
	}
	extraContext := s.buildFailoverChainContext(ctx, agent, failed, failureReason, chain, attempt, failed.Context, ev)
	task, err := s.Queries.CreateAutopilotTask(ctx, db.CreateAutopilotTaskParams{
		ID:                    dbid.NewV7(),
		AgentID:               agent.ID,
		RuntimeID:             tierRes.runtimeID,
		ModelOverride:         tierRes.modelOverride,
		ThinkingLevelOverride: tierRes.thinkingLevel,
		ServiceTierOverride:   tierRes.serviceTier,
		TierID:                tierRes.tierID,
		TierMemberID:          tierRes.memberID,
		TierParked:            tierParked,
		TierExplicit:          pgtype.Bool{Bool: false, Valid: true},
		TierQualityFallback:   pgtype.Bool{Bool: tierRes.qualityFallback, Valid: tierRes.qualityFallback},
		TierQualityUnverified: pgtype.Bool{Bool: tierRes.qualityUnverified, Valid: tierRes.qualityUnverified},
		Priority:              0,
		AutopilotRunID:        run.ID,
		TriggerSummary:        failed.TriggerSummary,
		OriginatorUserID:      failed.OriginatorUserID,
		AccountableUserID:     failed.AccountableUserID,
		RuleVersionID:         failed.RuleVersionID,
		OriginatorSource:      failed.OriginatorSource,
		TriggerEvidenceKind:   failed.TriggerEvidenceKind,
		TriggerEvidenceRefID:  failed.TriggerEvidenceRefID,
		Context:               extraContext,
	})
	if err != nil {
		return "", false
	}
	// update run
	if _, err := s.Queries.UpdateAutopilotRunRunning(ctx, db.UpdateAutopilotRunRunningParams{ID: run.ID, TaskID: task.ID}); err != nil {
		slog.Warn("failover autopilot: update run failed", "error", err)
	}
	// stamp superseded
	if err := s.Queries.SetTaskFailoverSupersededBy(ctx, db.SetTaskFailoverSupersededByParams{SupersededBy: util.UUIDToString(task.ID), ID: failed.ID}); err != nil {
		slog.Warn("failover autopilot: stamp failed", "error", err)
	}
	if tierQueuedOnly || task.TierParked {
		s.broadcastTaskEvent(ctx, protocol.EventTaskQueued, task)
	} else {
		s.NotifyTaskEnqueued(ctx, task)
	}
	return util.UUIDToString(task.ID), true
}

// failoverChatTierRun enqueues a replacement chat task on the next eligible
// tier for a zero-output chat turn failure (M-1089 3b). Because zero assistant
// bytes or tool calls were emitted, there is no double-speak risk.
func (s *TaskService) failoverChatTierRun(ctx context.Context, failed db.AgentTaskQueue, failureReason string, ev turnInterruptedEvidence) (string, bool) {
	if !failed.ChatSessionID.Valid {
		return "", false
	}
	agent, err := s.Queries.GetAgent(ctx, failed.AgentID)
	if err != nil {
		return "", false
	}
	chain := failoverChainFromContext(failed.Context)
	attempt := chain.Attempt
	if attempt < 1 {
		attempt = 1
	}
	if attempt >= tierFailoverMaxAttempts() {
		return "", false
	}
	excludeTierIDs, excludeMemberIDs := failoverExcludeSets(chain.History)
	if failed.TierMemberID.Valid {
		excludeMemberIDs[util.UUIDToString(failed.TierMemberID)] = true
	} else if failed.TierID.Valid {
		excludeTierIDs[util.UUIDToString(failed.TierID)] = true
	}
	if failureReason == taskfailure.ReasonPromptPolicyRefused.String() {
		if ag, aerr := s.Queries.GetAgent(ctx, failed.AgentID); aerr == nil {
			fbTiers, fbMembers := s.freebuffFailoverExclusions(ctx, ag)
			for id := range fbTiers {
				excludeTierIDs[id] = true
			}
			for id := range fbMembers {
				excludeMemberIDs[id] = true
			}
		}
	}
	override := TierTriggerOverride{
		SkipWarmAffinity: true,
		SkipEnqueueDedup: true,
		ExcludeTierIDs:   excludeTierIDs,
		ExcludeMemberIDs: excludeMemberIDs,
		SkipBlockerGuard: true,
	}
	tierRes, tierParked, tierQueuedOnly, tierErr := s.applyTierResolutionWithOverride(ctx, agent, pgtype.UUID{}, nil, override, failed.OriginatorUserID)
	if tierErr != nil {
		return "", false
	}
	extraContext := s.buildFailoverChainContext(ctx, agent, failed, failureReason, chain, attempt, failed.Context, ev)
	task, err := s.Queries.CreateChatTask(ctx, db.CreateChatTaskParams{
		ID:                     dbid.NewV7(),
		AgentID:                agent.ID,
		RuntimeID:              tierRes.runtimeID,
		ModelOverride:          tierRes.modelOverride,
		ThinkingLevelOverride:  tierRes.thinkingLevel,
		ServiceTierOverride:    tierRes.serviceTier,
		TierID:                 tierRes.tierID,
		TierMemberID:           tierRes.memberID,
		TierParked:             tierParked,
		TierExplicit:           pgtype.Bool{Bool: false, Valid: true},
		TierQualityFallback:    pgtype.Bool{Bool: tierRes.qualityFallback, Valid: tierRes.qualityFallback},
		TierQualityUnverified:  pgtype.Bool{Bool: tierRes.qualityUnverified, Valid: tierRes.qualityUnverified},
		Priority:               failed.Priority,
		ChatSessionID:          failed.ChatSessionID,
		ChatInputTaskID:        chatInputOwnerID(failed),
		InitiatorUserID:        failed.InitiatorUserID,
		OriginatorUserID:       failed.OriginatorUserID,
		AccountableUserID:      failed.AccountableUserID,
		OriginatorSource:       failed.OriginatorSource,
		TriggerEvidenceKind:    failed.TriggerEvidenceKind,
		TriggerEvidenceRefID:   failed.TriggerEvidenceRefID,
		ForceFreshSession:      pgtype.Bool{Bool: false, Valid: true},
		RuntimeMcpOverlay:      failed.RuntimeMcpOverlay,
		RuntimeConnectedApps:   failed.RuntimeConnectedApps,
		ChannelContextRevision: failed.ChannelContextRevision,
		Context:                extraContext,
	})
	if err != nil {
		return "", false
	}
	if err := s.Queries.SetTaskFailoverSupersededBy(ctx, db.SetTaskFailoverSupersededByParams{SupersededBy: util.UUIDToString(task.ID), ID: failed.ID}); err != nil {
		slog.Warn("failover chat: stamp failed", "error", err)
	}
	if tierQueuedOnly || task.TierParked {
		s.broadcastTaskEvent(ctx, protocol.EventTaskQueued, task)
	} else {
		s.NotifyTaskEnqueued(ctx, task)
	}
	return util.UUIDToString(task.ID), true
}

// failoverInheritedWakeupContext returns the prompt context a replacement must
// inherit from a wakeup-fired run: the rendered handoff note (instruction plus
// trigger facts) and the structured wakeup_evidence, tagged with the task it
// came from. It returns nothing for an ordinary run, whose trigger comment is
// already carried and whose note belongs to the failed run.
//
// wakeup_id/wakeup_revision/wakeup_chain are intentionally omitted: CheckClaim
// treats a context with wakeup_id as a live wakeup run and refuses it once the
// rule is spent or disabled, and the wakeup lifecycle queries cancel unstarted
// rows that carry it. The payload is what the replacement needs; the
// authorization was already spent by the run that failed.
func failoverInheritedWakeupContext(failed db.AgentTaskQueue) (string, []byte) {
	var source struct {
		WakeupID string          `json:"wakeup_id"`
		Evidence json.RawMessage `json:"wakeup_evidence"`
	}
	if err := json.Unmarshal(failed.Context, &source); err != nil || source.WakeupID == "" {
		return "", nil
	}
	inherited := map[string]any{"failover_of_task_id": util.UUIDToString(failed.ID)}
	if len(source.Evidence) > 0 && string(source.Evidence) != "null" {
		inherited["wakeup_evidence"] = source.Evidence
	}
	raw, err := json.Marshal(inherited)
	if err != nil {
		return "", nil
	}
	return failed.HandoffNote.String, raw
}

// isFreebuffRuntime reports whether a runtime record denotes a Freebuff
// Desktop runtime. Freebuff Desktop runs on the codebuddy provider, so the
// provider alone is not enough; the name (or a freebuff block in metadata)
// is the signal. Never key on provider == "freebuff" (that is the legacy CLI
// provider, a different runtime family).
func isFreebuffRuntime(rt db.AgentRuntime) bool {
	if strings.Contains(strings.ToLower(rt.Name), "freebuff") {
		return true
	}
	if rt.CustomName.Valid && strings.Contains(strings.ToLower(rt.CustomName.String), "freebuff") {
		return true
	}
	if len(rt.Metadata) > 0 {
		var m map[string]any
		if err := json.Unmarshal(rt.Metadata, &m); err == nil {
			if v, ok := m["freebuff"]; ok && v != nil {
				if b, ok := v.(bool); ok {
					if b {
						return true
					}
				} else {
					return true
				}
			}
		}
		if strings.Contains(strings.ToLower(string(rt.Metadata)), "freebuff") {
			return true
		}
	}
	return false
}

// freebuffFailoverExclusions enumerates every tier/member that lives on a
// Freebuff Desktop runtime for the agent, so a prompt-policy refusal can
// exclude the whole Freebuff family at once (M-1244).
func (s *TaskService) freebuffFailoverExclusions(ctx context.Context, agent db.Agent) (map[string]bool, map[string]bool) {
	tierIDs := map[string]bool{}
	memberIDs := map[string]bool{}
	var candidates []db.ModelTier
	if roleRunEnabled(ctx, s, agent) {
		roleKey := ""
		if agent.TierRole.Valid {
			roleKey = normalizeTierRole(agent.TierRole.String)
		}
		if !tierRoleKeyPattern.MatchString(roleKey) {
			return tierIDs, memberIDs
		}
		tiers, _, _, err := s.roleTierCandidates(ctx, agent.WorkspaceID, roleKey)
		if err != nil {
			return tierIDs, memberIDs
		}
		candidates = tiers
	} else {
		if !agent.UseTiers {
			return tierIDs, memberIDs
		}
		role := tierAgentRole(agent)
		selections, err := s.Queries.ListAgentTiersForRole(ctx, db.ListAgentTiersForRoleParams{
			AgentID: agent.ID,
			Role:    role,
		})
		if err != nil {
			return tierIDs, memberIDs
		}
		roleConfig := s.tierRoleConfig(ctx, selections, role)
		for _, sel := range selections {
			if !sel.Enabled || sel.ManualOnly {
				continue
			}
			if role == "" {
				if !sel.AutoPick {
					continue
				}
			} else if setting, ok := roleConfig[util.UUIDToString(sel.ID)]; !ok || !setting.autoPick {
				continue
			}
			candidates = append(candidates, sel)
		}
	}
	if len(candidates) == 0 {
		return tierIDs, memberIDs
	}
	membersByTier, runtimes := s.batchTierMembersAndRuntimes(ctx, candidates)
	for _, t := range candidates {
		tid := util.UUIDToString(t.ID)
		members, batched := membersByTier[tid]
		if batched && len(members) > 0 {
			allFree := true
			hasFree := false
			for _, m := range members {
				memberFree := false
				if m.RuntimeID.Valid {
					if rt, ok := runtimes[util.UUIDToString(m.RuntimeID)]; ok && isFreebuffRuntime(rt) {
						memberFree = true
					}
				}
				if memberFree {
					hasFree = true
					memberIDs[util.UUIDToString(m.ID)] = true
				} else {
					allFree = false
				}
			}
			if allFree && hasFree {
				tierIDs[tid] = true
			}
		} else {
			if t.RuntimeID.Valid {
				if rt, ok := runtimes[util.UUIDToString(t.RuntimeID)]; ok && isFreebuffRuntime(rt) {
					tierIDs[tid] = true
				}
			}
		}
	}
	return tierIDs, memberIDs
}
