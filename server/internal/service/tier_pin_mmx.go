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

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/dbid"
)

// cardTierFailureThreshold is the number of failed runs on one tier, for one
// card and agent, after which that tier is excluded from the agent's runs.
const cardTierFailureThreshold = 2

// cardTierEscalationPrefix prefixes the card-metadata key that records a
// one-shot circuit-breaker escalation to Claude Arc for an agent.
const cardTierEscalationPrefix = "tier_breaker_escalated_"

// cardTierFailuresKey returns the card-metadata key holding agentID's per-tier
// failure counts for the card.
func cardTierFailuresKey(agentID pgtype.UUID) string {
	return "tier_failures_" + util.UUIDToString(agentID)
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

// cardTierFailureCounts reads agentID's per-tier failure counts from a card's
// metadata. A missing or malformed value reads as no failures.
func cardTierFailureCounts(issue db.Issue, agentID pgtype.UUID) map[string]int {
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
	return counts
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

// maybeEscalateCardTierFailure reloads the card after a non-failover failure
// and escalates once to Claude Arc if failedTierID has reached the circuit
// breaker threshold.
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
	counts := cardTierFailureCounts(issue, agentID)
	if counts[util.UUIDToString(failedTierID)] < cardTierFailureThreshold {
		return false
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
// resolutions for that agent exclude the tier (withCardTierExclusions).
// Best-effort: metadata trouble is logged and never fails the run.
func (s *TaskService) recordCardTierFailure(ctx context.Context, issue db.Issue, agentID, failedTierID pgtype.UUID) {
	if s == nil || s.Queries == nil || !agentID.Valid || !failedTierID.Valid {
		return
	}
	counts := cardTierFailureCounts(issue, agentID)
	counts[util.UUIDToString(failedTierID)]++
	if err := writeCardTierFailureCounts(ctx, s.Queries, issue, agentID, counts); err != nil {
		slog.Warn("tier pin: record card tier failure failed",
			"issue_id", util.UUIDToString(issue.ID), "error", err)
	}
}

// clearCardTierFailuresInTx clears the count for the tier a run just succeeded
// on, for that agent. Other tiers keep their counts: a success elsewhere must
// not undo the exclusion of a tier that keeps failing. Best-effort: errors are
// logged, never returned, so the completion is not failed.
func clearCardTierFailuresInTx(ctx context.Context, qtx *db.Queries, t db.AgentTaskQueue) {
	if !t.IssueID.Valid || !t.AgentID.Valid || !t.TierID.Valid {
		return
	}
	issue, err := qtx.GetIssue(ctx, t.IssueID)
	if err != nil {
		slog.Warn("tier pin: load card for recovery failed",
			"issue_id", util.UUIDToString(t.IssueID), "error", err)
		return
	}
	counts := cardTierFailureCounts(issue, t.AgentID)
	tierKey := util.UUIDToString(t.TierID)
	if _, ok := counts[tierKey]; !ok {
		return
	}
	delete(counts, tierKey)
	if len(counts) == 0 {
		if _, err := qtx.DeleteIssueMetadataKey(ctx, db.DeleteIssueMetadataKeyParams{
			ID:          issue.ID,
			WorkspaceID: issue.WorkspaceID,
			Key:         cardTierFailuresKey(t.AgentID),
		}); err != nil {
			slog.Warn("tier pin: clear card tier failures failed",
				"issue_id", util.UUIDToString(issue.ID), "error", err)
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
