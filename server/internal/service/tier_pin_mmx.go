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
	"log/slog"
	"sort"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// cardTierFailureThreshold is the number of failed runs on one tier, for one
// card and agent, after which that tier is excluded from the agent's runs.
const cardTierFailureThreshold = 2

// cardTierFailuresKey returns the card-metadata key holding agentID's per-tier
// failure counts for the card.
func cardTierFailuresKey(agentID pgtype.UUID) string {
	return "tier_failures_" + util.UUIDToString(agentID)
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
// restamp and stale-tier move. Exclusions are soft: when they leave no
// candidate with capacity, the resolution is retried without them and the
// fallback is logged, so a card cannot queue forever on its only tier.

// applyRoleTierResolutionForConversation is the Role decision point with the
// card's exclusions merged in.
func (s *TaskService) applyRoleTierResolutionForConversation(ctx context.Context, role db.Agent, workspaceID pgtype.UUID, scope tierConversationScope, properties []byte, override TierTriggerOverride) (tierResolution, pgtype.Bool, bool, error) {
	pinned := s.withCardTierExclusions(ctx, role, scope.issueID, override)
	if len(pinned.ExcludeTierIDs) != len(override.ExcludeTierIDs) {
		res, parked, queuedOnly, err := s.applyRoleTierResolutionUnpinned(ctx, role, workspaceID, scope, properties, pinned)
		if err != nil || !queuedOnly {
			return res, parked, queuedOnly, err
		}
		logCardTierFallback(scope.issueID, role.ID)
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
		logCardTierFallback(scope.issueID, agent.ID)
	}
	return s.resolveAgentTierUnpinned(ctx, agent, scope, properties, override)
}

func logCardTierFallback(issueID, agentID pgtype.UUID) {
	slog.Warn("tier pin: card exclusions left no candidate tier; resolving without them",
		"issue_id", util.UUIDToString(issueID), "agent_id", util.UUIDToString(agentID))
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
