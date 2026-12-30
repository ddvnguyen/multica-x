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
// State lives in the card's metadata, one key per agent:
//   - tier_failures_<agentID> (object): tierID -> failed runs on that tier.
//
// Counts are per agent, so another Role on the same card is unaffected. Every
// failed run on a tier counts, including terminal refusals and same-tier
// auto-retries. A successful completion on a tier by the agent clears its key:
// the chain is working again. An Owner can also reset it by deleting the key.

import (
	"context"
	"encoding/json"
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
// metadata. Missing or non-numeric values read as 0 and are dropped.
func cardTierFailureCounts(issue db.Issue, agentID pgtype.UUID) map[string]int {
	counts := map[string]int{}
	raw, ok := util.JSONObjectOrEmpty(issue.Metadata)[cardTierFailuresKey(agentID)].(map[string]any)
	if !ok {
		return counts
	}
	for tierID, v := range raw {
		switch n := v.(type) {
		case float64:
			counts[tierID] = int(n)
		case int:
			counts[tierID] = n
		case int64:
			counts[tierID] = int(n)
		}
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

// recordCardTierFailure counts one failed run of agentID on failedTierID
// against the card. Once the count reaches cardTierFailureThreshold, later
// resolutions for that agent exclude the tier (withCardTierExclusions).
func (s *TaskService) recordCardTierFailure(ctx context.Context, issue db.Issue, agentID, failedTierID pgtype.UUID) {
	if !agentID.Valid || !failedTierID.Valid {
		return
	}
	counts := cardTierFailureCounts(issue, agentID)
	counts[util.UUIDToString(failedTierID)]++
	s.setIssueMetadataKey(ctx, issue.ID, issue.WorkspaceID, cardTierFailuresKey(agentID), counts)
}

// clearCardTierFailuresInTx clears agentID's failure counts on the card after a
// successful run on a tier. Best-effort: metadata trouble must not fail the
// completion, so errors are logged.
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
	if len(cardTierFailureCounts(issue, t.AgentID)) == 0 {
		return
	}
	if _, err := qtx.DeleteIssueMetadataKey(ctx, db.DeleteIssueMetadataKeyParams{
		ID:          issue.ID,
		WorkspaceID: issue.WorkspaceID,
		Key:         cardTierFailuresKey(t.AgentID),
	}); err != nil {
		slog.Warn("tier pin: clear card tier failures failed",
			"issue_id", util.UUIDToString(issue.ID), "error", err)
	}
}

// setIssueMetadataKey writes a single metadata key on an issue, best-effort.
// Failures are logged, never returned: pinning must never fail a run.
func (s *TaskService) setIssueMetadataKey(ctx context.Context, issueID, workspaceID pgtype.UUID, key string, value any) {
	if s == nil || s.Queries == nil {
		return
	}
	raw, err := json.Marshal(value)
	if err != nil {
		slog.Warn("tier pin: marshal metadata value failed", "key", key, "error", err)
		return
	}
	if _, err := s.Queries.SetIssueMetadataKey(ctx, db.SetIssueMetadataKeyParams{
		ID:          issueID,
		WorkspaceID: workspaceID,
		Key:         key,
		Value:       raw,
	}); err != nil {
		slog.Warn("tier pin: set card metadata failed",
			"issue_id", util.UUIDToString(issueID), "key", key, "error", err)
	}
}
