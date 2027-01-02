package service

// M-1292: card-level tier exclusion after repeated failures.
//
// The two-failure rule: after two failed runs on one tier for a card, the
// card stops retrying that tier for the agent (Role) that failed. The effect
// is an ExcludeTierIDs entry on every later resolution, never a TierID pick:
// an explicit pick stamps tier_explicit (no failover, including on
// runtime-down) and fails a Role whose tier list lacks the tier with
// errUnknownTier. Exclusions never count for IsZero, so they stay soft, like
// the failover exclusion sets they are merged with.
//
// State lives in the card's metadata, one key per agent. Issue metadata is
// primitive-only (IssueMetadataSchema), so the value is a JSON-encoded string:
//   - tier_failures_<agentID> = "{\"<tierID>\":<failed runs>, ...}"
//
// Counts are per agent, so another Role on the same card is unaffected. Only
// runs that fail on the tier count, and infrastructure faults (runtime offline,
// restart, queue expiry, interrupted turn: tierRuntimeDownReasons) do not. A
// successful run on a tier clears that tier's count for the agent; the other
// tiers keep theirs. An Owner can also reset the chain by deleting the key.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/dbid"
)

// cardTierFailureThreshold is the number of failed runs on one tier, for one
// card and agent, after which that tier is excluded from the agent's runs.
const cardTierFailureThreshold = 2

// cardTierFailuresAtPrefix prefixes the card-metadata key holding unix-second
// timestamps for each recorded failure count so exclusions expire after the
// tier cooldown instead of banning the tier permanently (M-1332).
const cardTierFailuresAtPrefix = "tier_failures_at_"

// cardTierFailureTTL is how long a recorded per-tier failure count stays active
// before expiring automatically after the tier cooldown window.
const cardTierFailureTTL = DefaultTierCooldown

// cardTierEscalationPrefix prefixes the card-metadata key that records a
// one-shot circuit-breaker escalation to Claude Arc for an agent.
const cardTierEscalationPrefix = "tier_breaker_escalated_"

// cardTierFailuresKey returns the card-metadata key holding agentID's per-tier
// failure counts for the card.
func cardTierFailuresKey(agentID pgtype.UUID) string {
	return "tier_failures_" + util.UUIDToString(agentID)
}

// cardTierFailuresAtKey returns the card-metadata key holding unix-second
// timestamps matching cardTierFailuresKey(agentID).
func cardTierFailuresAtKey(agentID pgtype.UUID) string {
	return cardTierFailuresAtPrefix + util.UUIDToString(agentID)
}

// cardTierEscalationKey returns the card-metadata key recording whether
// agentID's circuit breaker already escalated to Claude Arc on this card.
func cardTierEscalationKey(agentID pgtype.UUID) string {
	return cardTierEscalationPrefix + util.UUIDToString(agentID)
}

// cardTierEscalated reports whether the card already escalated once for
// agentID after exhausting healthy fallback tiers.
func cardTierEscalated(issue db.Issue, agentID pgtype.UUID) bool {
	raw, ok := util.JSONObjectOrEmpty(issue.Metadata)[cardTierEscalationKey(agentID)].(string)
	return ok && raw != ""
}

// cardTierFailureTimestamps reads agentID's per-tier failure unix timestamps
// from a card's metadata. Missing or malformed values read as empty.
func cardTierFailureTimestamps(issue db.Issue, agentID pgtype.UUID) map[string]int64 {
	raw, ok := util.JSONObjectOrEmpty(issue.Metadata)[cardTierFailuresAtKey(agentID)].(string)
	if !ok || raw == "" {
		return map[string]int64{}
	}
	var ts map[string]int64
	if err := json.Unmarshal([]byte(raw), &ts); err != nil || ts == nil {
		return map[string]int64{}
	}
	return ts
}

// cardTierFailureCountsAt reads agentID's active per-tier failure counts from
// a card's metadata as of now. Only tripped tiers (count >=
// cardTierFailureThreshold) expire after cardTierFailureTTL, downgrading to
// cardTierFailureThreshold-1 so the exclusion releases after the cooldown while
// one more failure immediately re-trips. A count of 1 never expires, so slow
// failures more than cardTierFailureTTL apart still trip the breaker (M-1332).
// Legacy entries without timestamps stay active.
func cardTierFailureCountsAt(issue db.Issue, agentID pgtype.UUID, now time.Time) map[string]int {
	raw, ok := util.JSONObjectOrEmpty(issue.Metadata)[cardTierFailuresKey(agentID)].(string)
	if !ok || raw == "" {
		return map[string]int{}
	}
	var counts map[string]int
	if err := json.Unmarshal([]byte(raw), &counts); err != nil || counts == nil {
		slog.Warn("tier pin: malformed card tier failure counts ignored",
			"issue_id", util.UUIDToString(issue.ID), "error", err)
		return map[string]int{}
	}
	timestamps := cardTierFailureTimestamps(issue, agentID)
	for tierID, unixSec := range timestamps {
		if n := counts[tierID]; n >= cardTierFailureThreshold && unixSec > 0 && now.Sub(time.Unix(unixSec, 0)) >= cardTierFailureTTL {
			counts[tierID] = cardTierFailureThreshold - 1
		}
	}
	return counts
}

// clearCardTierFailuresOnManualRerunMMX clears the card's breaker state when a
// human member manually triggers RerunIssue.
func (s *TaskService) clearCardTierFailuresOnManualRerunMMX(ctx context.Context, issue db.Issue, actorUserID, agentID pgtype.UUID) {
	if actorUserID.Valid && agentID.Valid {
		s.ClearCardTierFailuresForAgent(ctx, issue, agentID)
	}
}

// cardTierFailureCounts reads agentID's active per-tier failure counts from a
// card's metadata as of time.Now().
func cardTierFailureCounts(issue db.Issue, agentID pgtype.UUID) map[string]int {
	return cardTierFailureCountsAt(issue, agentID, time.Now())
}

// cardTierWouldExceedBreaker reports whether one more failure of agentID on
// tierID would reach cardTierFailureThreshold. Used inside auto-retry paths
// before post-commit recordCardTierFailure runs, so CreateRetryTask does not
// clone a parent onto a tier that just hit its 2nd consecutive failure.
func cardTierWouldExceedBreaker(ctx context.Context, q *db.Queries, issueID, agentID, tierID pgtype.UUID) bool {
	if q == nil || !issueID.Valid || !agentID.Valid || !tierID.Valid {
		return false
	}
	issue, err := q.GetIssue(ctx, issueID)
	if err != nil {
		slog.Warn("tier circuit breaker: load card for retry check failed",
			"issue_id", util.UUIDToString(issueID), "error", err)
		return false
	}
	return cardTierFailureCounts(issue, agentID)[util.UUIDToString(tierID)]+1 >= cardTierFailureThreshold
}

// cardExcludedTierIDs lists the tiers agentID has failed on at least
// cardTierFailureThreshold times for the card, sorted for stable output.
func cardExcludedTierIDs(issue db.Issue, agentID pgtype.UUID) []string {
	var out []string
	for tierID, n := range cardTierFailureCounts(issue, agentID) {
		if n >= cardTierFailureThreshold {
			out = append(out, tierID)
		}
	}
	sort.Strings(out)
	return out
}

// applyCardTierExclusions merges the card's excluded tiers for agentID into the
// override's ExcludeTierIDs. It never sets TierID, so IsZero stays true, the
// run is not stamped tier_explicit, and it keeps its failover path. An explicit
// pick and a chat-scoped turn are returned untouched.
func applyCardTierExclusions(issue db.Issue, agentID pgtype.UUID, override TierTriggerOverride) TierTriggerOverride {
	if override.TierID.Valid || override.ChatSessionID.Valid {
		return override
	}
	excluded := cardExcludedTierIDs(issue, agentID)
	if len(excluded) == 0 {
		return override
	}
	merged := make(map[string]bool, len(override.ExcludeTierIDs)+len(excluded))
	for id := range override.ExcludeTierIDs {
		merged[id] = true
	}
	for _, id := range excluded {
		merged[id] = true
	}
	override.ExcludeTierIDs = merged
	return override
}

// withCardTierExclusions loads the card and applies applyCardTierExclusions.
// A read failure falls back to the unmodified override: exclusions are soft.
func (s *TaskService) withCardTierExclusions(ctx context.Context, agent db.Agent, issueID pgtype.UUID, override TierTriggerOverride) TierTriggerOverride {
	if !issueID.Valid || !agent.ID.Valid || override.TierID.Valid || override.ChatSessionID.Valid {
		return override
	}
	issue, err := s.Queries.GetIssue(ctx, issueID)
	if err != nil {
		slog.Warn("tier pin: load card for exclusions failed",
			"issue_id", util.UUIDToString(issueID), "error", err)
		return override
	}
	return applyCardTierExclusions(issue, agent.ID, override)
}

// The two resolvers below wrap the Role and Agent decision points, not their
// callers, so every resolution honors the card: enqueue, wakeup, queued-row
// restamp and stale-tier move. Under M-1332's 2-failure circuit breaker,
// exclusions are hard: when they leave no healthy fallback tier, resolution
// refuses to retry the excluded failing tier instead of running a 3rd time.

// applyRoleTierResolutionForConversation is the Role decision point with the
// card's exclusions merged in.
func (s *TaskService) applyRoleTierResolutionForConversation(ctx context.Context, role db.Agent, workspaceID pgtype.UUID, scope tierConversationScope, properties []byte, override TierTriggerOverride) (tierResolution, pgtype.Bool, bool, error) {
	pinned := s.withCardTierExclusions(ctx, role, scope.issueID, override)
	if len(pinned.ExcludeTierIDs) != len(override.ExcludeTierIDs) {
		res, parked, queuedOnly, err := s.applyRoleTierResolutionUnpinned(ctx, role, workspaceID, scope, properties, pinned)
		if err != nil || !queuedOnly {
			return res, parked, queuedOnly, err
		}
		logCardTierCircuitBreaker(scope.issueID, role.ID)
		return res, parked, queuedOnly, err
	}
	return s.applyRoleTierResolutionUnpinned(ctx, role, workspaceID, scope, properties, override)
}

// resolveAgentTierForConversation is the Agent decision point with the card's
// exclusions merged in.
func (s *TaskService) resolveAgentTierForConversation(ctx context.Context, agent db.Agent, scope tierConversationScope, properties []byte, override TierTriggerOverride) (tierResolution, error) {
	pinned := s.withCardTierExclusions(ctx, agent, scope.issueID, override)
	if len(pinned.ExcludeTierIDs) != len(override.ExcludeTierIDs) {
		res, err := s.resolveAgentTierUnpinned(ctx, agent, scope, properties, pinned)
		if !errors.Is(err, errNoTierCapacity) {
			return res, err
		}
		logCardTierCircuitBreaker(scope.issueID, agent.ID)
		return tierResolution{}, err
	}
	return s.resolveAgentTierUnpinned(ctx, agent, scope, properties, override)
}

func logCardTierCircuitBreaker(issueID, agentID pgtype.UUID) {
	slog.Warn("tier circuit breaker: card exclusions left no healthy tier; refusing to retry excluded tier",
		"issue_id", util.UUIDToString(issueID), "agent_id", util.UUIDToString(agentID))
}

// findEscalationArchitect picks the workspace's escalation target when no
// healthy fallback tier remains: prefers "Claude Arc", then an architect role
// agent, then an agent named "Architect". Archived agents are skipped.
func (s *TaskService) findEscalationArchitect(ctx context.Context, workspaceID pgtype.UUID) (db.Agent, bool) {
	if s == nil || s.Queries == nil || !workspaceID.Valid {
		return db.Agent{}, false
	}
	agents, err := s.Queries.ListAgents(ctx, workspaceID)
	if err != nil {
		slog.Warn("tier circuit breaker: list agents for escalation failed",
			"workspace_id", util.UUIDToString(workspaceID), "error", err)
		return db.Agent{}, false
	}
	var roleMatch, nameMatch db.Agent
	hasRole, hasName := false, false
	for _, a := range agents {
		if a.ArchivedAt.Valid {
			continue
		}
		if strings.EqualFold(a.Name, "Claude Arc") {
			return a, true
		}
		if !hasRole && a.TierRole.Valid && strings.EqualFold(a.TierRole.String, "architect") {
			roleMatch = a
			hasRole = true
		}
		if !hasName && strings.EqualFold(a.Name, "Architect") {
			nameMatch = a
			hasName = true
		}
	}
	if hasRole {
		return roleMatch, true
	}
	if hasName {
		return nameMatch, true
	}
	return db.Agent{}, false
}

// hasHealthyNonExcludedTier reports whether agent still has at least one
// enabled, non-excluded tier on issue whose runtime is claimable and not in
// cooldown. Busy slots (free <= 0) do NOT count as unhealthy so transient
// contention never triggers a false "no healthy fallback tier" escalation.
func (s *TaskService) hasHealthyNonExcludedTier(ctx context.Context, agent db.Agent, issue db.Issue) bool {
	if s == nil || s.Queries == nil || !agent.ID.Valid || !issue.WorkspaceID.Valid {
		return false
	}
	var candidates []db.ModelTier
	var err error
	if agent.TierRole.Valid && strings.TrimSpace(agent.TierRole.String) != "" {
		candidates, _, _, err = s.roleTierCandidates(ctx, issue.WorkspaceID, agent.TierRole.String)
	} else {
		role := tierAgentRole(agent)
		selections, serr := s.Queries.ListAgentTiersForRole(ctx, db.ListAgentTiersForRoleParams{
			AgentID: agent.ID,
			Role:    role,
		})
		if serr != nil {
			err = serr
		} else {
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
	}
	if err != nil || len(candidates) == 0 {
		return false
	}
	excluded := make(map[string]bool)
	for _, id := range cardExcludedTierIDs(issue, agent.ID) {
		excluded[id] = true
	}
	remaining := make([]db.ModelTier, 0, len(candidates))
	for _, t := range candidates {
		if !t.Enabled || excluded[util.UUIDToString(t.ID)] {
			continue
		}
		remaining = append(remaining, t)
	}
	if len(remaining) == 0 {
		return false
	}
	membersByTier, runtimes := s.batchTierMembersAndRuntimes(ctx, remaining)
	now := time.Now()
	for _, t := range remaining {
		members := membersByTier[util.UUIDToString(t.ID)]
		if len(members) == 0 {
			if tierCoolingDown(t.CooldownUntil, now) || !t.RuntimeID.Valid {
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

// maybeEscalateCardTierFailure reloads the card after a non-failover failure
// and escalates once to Claude Arc if failedTierID has reached the circuit
// breaker threshold AND resolution with the card's exclusions finds no healthy
// remaining tier (busy is not unhealthy).
func (s *TaskService) maybeEscalateCardTierFailure(ctx context.Context, issueID, agentID, failedTierID pgtype.UUID, failureReason string) bool {
	if s == nil || s.Queries == nil || !issueID.Valid || !agentID.Valid || !failedTierID.Valid {
		return false
	}
	issue, err := s.Queries.GetIssue(ctx, issueID)
	if err != nil {
		slog.Warn("tier circuit breaker: reload card for escalation failed",
			"issue_id", util.UUIDToString(issueID), "error", err)
		return false
	}
	if cardTierEscalated(issue, agentID) {
		return false
	}
	counts := cardTierFailureCounts(issue, agentID)
	if counts[util.UUIDToString(failedTierID)] < cardTierFailureThreshold {
		return false
	}
	if agent, aerr := s.Queries.GetAgent(ctx, agentID); aerr == nil {
		if s.hasHealthyNonExcludedTier(ctx, agent, issue) {
			return false
		}
	}
	return s.escalateCardTierCircuitBreaker(ctx, issue, agentID, failedTierID, failureReason)
}

// escalateCardTierCircuitBreaker records a one-shot escalation marker on the
// card and posts a single comment mentioning Claude Arc (or the workspace
// architect fallback) with the failure class. Subsequent calls for the same
// (issue, agent) are no-ops until a run succeeds and clears the marker.
func (s *TaskService) escalateCardTierCircuitBreaker(ctx context.Context, issue db.Issue, agentID, failedTierID pgtype.UUID, failureReason string) bool {
	if s == nil || s.Queries == nil || !issue.ID.Valid || !agentID.Valid || !failedTierID.Valid {
		return false
	}
	if cardTierEscalated(issue, agentID) {
		return false
	}
	reason := strings.TrimSpace(failureReason)
	if reason == "" {
		reason = "unknown"
	}
	tierLabel := util.UUIDToString(failedTierID)
	if mt, err := s.Queries.GetModelTierInWorkspace(ctx, db.GetModelTierInWorkspaceParams{
		ID:          failedTierID,
		WorkspaceID: issue.WorkspaceID,
	}); err == nil && strings.TrimSpace(mt.Name) != "" {
		tierLabel = mt.Name
	}

	markerVal, err := json.Marshal(reason)
	if err != nil {
		slog.Warn("tier circuit breaker: marshal escalation marker failed",
			"issue_id", util.UUIDToString(issue.ID), "error", err)
		return false
	}
	if _, err := s.Queries.SetIssueMetadataKey(ctx, db.SetIssueMetadataKeyParams{
		ID:          issue.ID,
		WorkspaceID: issue.WorkspaceID,
		Key:         cardTierEscalationKey(agentID),
		Value:       markerVal,
	}); err != nil {
		slog.Warn("tier circuit breaker: write escalation marker failed",
			"issue_id", util.UUIDToString(issue.ID), "error", err)
		return false
	}

	arch, hasArch := s.findEscalationArchitect(ctx, issue.WorkspaceID)
	excluded := cardExcludedTierIDs(issue, agentID)
	var msg string
	if hasArch {
		msg = fmt.Sprintf(
			"[@%s](mention://agent/%s) Circuit breaker tripped after %d failures on tier `%s` (failure class: `%s`). No healthy fallback tier is available; excluded tiers: %s. Escalating once for triage instead of retrying.",
			arch.Name, util.UUIDToString(arch.ID), cardTierFailureThreshold, tierLabel, reason, strings.Join(excluded, ", "),
		)
	} else {
		msg = fmt.Sprintf(
			"Circuit breaker tripped after %d failures on tier `%s` (failure class: `%s`). No healthy fallback tier is available; excluded tiers: %s. No architect agent found for mention escalation; refusing further retries on excluded tiers.",
			cardTierFailureThreshold, tierLabel, reason, strings.Join(excluded, ", "),
		)
	}
	var saved db.Comment
	savedOK := s.saveAgentComment(ctx, db.CreateCommentParams{
		ID:       dbid.NewV7(),
		IssueID:  issue.ID,
		AuthorID: agentID,
		Content:  msg,
		Type:     "comment",
	}, func(ctx context.Context, _ db.Issue, params db.CreateCommentParams) (db.CreateCommentRow, error) {
		row, err := s.Queries.CreateComment(ctx, params)
		if err == nil {
			saved = row.Comment()
		}
		return row, err
	})
	if savedOK && hasArch && s.CommentTriggers != nil {
		s.CommentTriggers.DispatchSynthesizedCommentTriggers(ctx, issue, saved)
	}
	slog.Warn("tier circuit breaker: escalated card after exhausted fallback tiers",
		"issue_id", util.UUIDToString(issue.ID),
		"agent_id", util.UUIDToString(agentID),
		"failed_tier_id", util.UUIDToString(failedTierID),
		"failure_reason", reason,
		"architect_found", hasArch,
		"comment_saved", savedOK,
	)
	return true
}

// recordCardTierFailure counts one failed run of agentID on failedTierID
// against the card. Once the count reaches cardTierFailureThreshold, later
// resolutions for that agent exclude the tier (withCardTierExclusions) until
// cardTierFailureTTL elapses, the tier succeeds, or a member manually reruns
// or reassigns the card. Best-effort: metadata trouble is logged and never
// fails the run.
func (s *TaskService) recordCardTierFailure(ctx context.Context, issue db.Issue, agentID, failedTierID pgtype.UUID) {
	if s == nil || s.Queries == nil || !agentID.Valid || !failedTierID.Valid {
		return
	}
	now := time.Now()
	counts := cardTierFailureCountsAt(issue, agentID, now)
	timestamps := cardTierFailureTimestamps(issue, agentID)
	for tierID := range timestamps {
		if _, ok := counts[tierID]; !ok {
			delete(timestamps, tierID)
		}
	}
	tierKey := util.UUIDToString(failedTierID)
	counts[tierKey]++
	timestamps[tierKey] = now.Unix()
	if err := writeCardTierFailureCounts(ctx, s.Queries, issue, agentID, counts); err != nil {
		slog.Warn("tier pin: record card tier failure failed",
			"issue_id", util.UUIDToString(issue.ID), "error", err)
	}
	if err := writeCardTierFailureTimestamps(ctx, s.Queries, issue, agentID, timestamps); err != nil {
		slog.Warn("tier pin: record card tier failure timestamp failed",
			"issue_id", util.UUIDToString(issue.ID), "error", err)
	}
}

// ClearCardTierFailuresForAgent clears all circuit breaker failure counts,
// timestamps, and the one-shot escalation marker for agentID on issue. Called
// on a member's manual rerun or reassign so transient failures never ban a
// tier permanently (M-1332). Best-effort: errors are logged, never returned.
func (s *TaskService) ClearCardTierFailuresForAgent(ctx context.Context, issue db.Issue, agentID pgtype.UUID) {
	if s == nil || s.Queries == nil || !issue.ID.Valid || !issue.WorkspaceID.Valid || !agentID.Valid {
		return
	}
	for _, key := range []string{
		cardTierFailuresKey(agentID),
		cardTierFailuresAtKey(agentID),
		cardTierEscalationKey(agentID),
		cardIdleWatchdogStrikesKey(agentID),
		cardIdleWatchdogRetryAfterKey(agentID),
	} {
		if _, err := s.Queries.DeleteIssueMetadataKey(ctx, db.DeleteIssueMetadataKeyParams{
			ID:          issue.ID,
			WorkspaceID: issue.WorkspaceID,
			Key:         key,
		}); err != nil {
			slog.Warn("tier circuit breaker: clear metadata key failed",
				"issue_id", util.UUIDToString(issue.ID), "key", key, "error", err)
		}
	}
}

// clearCardTierFailuresInTx clears the count for the tier a run just succeeded
// on, for that agent. Other tiers keep their counts: a success elsewhere must
// not undo the exclusion of a tier that keeps failing. Best-effort: errors are
// logged, never returned, so the completion is not failed.
func clearCardTierFailuresInTx(ctx context.Context, qtx *db.Queries, t db.AgentTaskQueue) {
	if !t.IssueID.Valid || !t.AgentID.Valid {
		return
	}
	issue, err := qtx.GetIssue(ctx, t.IssueID)
	if err != nil {
		slog.Warn("tier pin: load card for recovery failed",
			"issue_id", util.UUIDToString(t.IssueID), "error", err)
		return
	}
	clearCardIdleWatchdogBackoffInTx(ctx, qtx, issue, t.AgentID)
	if !t.TierID.Valid {
		if cardTierEscalated(issue, t.AgentID) {
			if _, err := qtx.DeleteIssueMetadataKey(ctx, db.DeleteIssueMetadataKeyParams{
				ID:          issue.ID,
				WorkspaceID: issue.WorkspaceID,
				Key:         cardTierEscalationKey(t.AgentID),
			}); err != nil {
				slog.Warn("idle watchdog breaker: clear escalation marker failed",
					"issue_id", util.UUIDToString(issue.ID), "error", err)
			}
		}
		return
	}
	counts := cardTierFailureCountsAt(issue, t.AgentID, time.Now())
	timestamps := cardTierFailureTimestamps(issue, t.AgentID)
	tierKey := util.UUIDToString(t.TierID)
	if _, ok := counts[tierKey]; !ok {
		return
	}
	delete(counts, tierKey)
	delete(timestamps, tierKey)
	for tierID := range timestamps {
		if _, ok := counts[tierID]; !ok {
			delete(timestamps, tierID)
		}
	}
	if len(counts) == 0 {
		for _, key := range []string{cardTierFailuresKey(t.AgentID), cardTierFailuresAtKey(t.AgentID)} {
			if _, err := qtx.DeleteIssueMetadataKey(ctx, db.DeleteIssueMetadataKeyParams{
				ID:          issue.ID,
				WorkspaceID: issue.WorkspaceID,
				Key:         key,
			}); err != nil {
				slog.Warn("tier pin: clear card tier failures failed",
					"issue_id", util.UUIDToString(issue.ID), "key", key, "error", err)
			}
		}
		if cardTierEscalated(issue, t.AgentID) {
			if _, err := qtx.DeleteIssueMetadataKey(ctx, db.DeleteIssueMetadataKeyParams{
				ID:          issue.ID,
				WorkspaceID: issue.WorkspaceID,
				Key:         cardTierEscalationKey(t.AgentID),
			}); err != nil {
				slog.Warn("tier circuit breaker: clear escalation marker failed",
					"issue_id", util.UUIDToString(issue.ID), "error", err)
			}
		}
		return
	}
	if err := writeCardTierFailureCounts(ctx, qtx, issue, t.AgentID, counts); err != nil {
		slog.Warn("tier pin: clear card tier failure failed",
			"issue_id", util.UUIDToString(issue.ID), "error", err)
	}
	if err := writeCardTierFailureTimestamps(ctx, qtx, issue, t.AgentID, timestamps); err != nil {
		slog.Warn("tier pin: clear card tier failure timestamp failed",
			"issue_id", util.UUIDToString(issue.ID), "error", err)
	}
}

// writeCardTierFailureCounts stores agentID's counts on the card as one
// primitive metadata value: the JSON text of the counts, itself a JSON string.
func writeCardTierFailureCounts(ctx context.Context, q *db.Queries, issue db.Issue, agentID pgtype.UUID, counts map[string]int) error {
	encoded, err := json.Marshal(counts)
	if err != nil {
		return err
	}
	value, err := json.Marshal(string(encoded))
	if err != nil {
		return err
	}
	_, err = q.SetIssueMetadataKey(ctx, db.SetIssueMetadataKeyParams{
		ID:          issue.ID,
		WorkspaceID: issue.WorkspaceID,
		Key:         cardTierFailuresKey(agentID),
		Value:       value,
	})
	return err
}

// writeCardTierFailureTimestamps stores agentID's per-tier failure unix
// timestamps on the card as one primitive metadata value.
func writeCardTierFailureTimestamps(ctx context.Context, q *db.Queries, issue db.Issue, agentID pgtype.UUID, timestamps map[string]int64) error {
	encoded, err := json.Marshal(timestamps)
	if err != nil {
		return err
	}
	value, err := json.Marshal(string(encoded))
	if err != nil {
		return err
	}
	_, err = q.SetIssueMetadataKey(ctx, db.SetIssueMetadataKeyParams{
		ID:          issue.ID,
		WorkspaceID: issue.WorkspaceID,
		Key:         cardTierFailuresAtKey(agentID),
		Value:       value,
	})
	return err
}
