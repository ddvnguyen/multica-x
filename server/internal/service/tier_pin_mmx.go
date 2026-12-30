package service

// M-1292: card-level tier pinning.
//
// The two-failure rule used to live only in the mmx-tier-failover skill
// guidance: after two refusals/failures on one tier for a single card, the
// card should stop retrying that tier and move to the next one in the
// failover chain. Nothing in code enforced it, so a card kept burning
// attempts on the dead tier across separate runs.
//
// This file persists that decision on the card (issue) itself, in its
// metadata JSONB, so every subsequent run for the card sees it:
//
//   - tier_failures_<tierID> (number): consecutive failures observed on
//     <tierID> for this card.
//   - pinned_tier_id (string): once a tier has failed twice, the tier id
//     the card is pinned to. A run with a pinned tier resolves to it.
//
// The pin is cleared only on an explicit reset: an Owner action (deleting
// the metadata key) or a successful run on the pinned tier ("tier
// recovery").

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

const (
	// IssueMetadataKeyPinnedTierID is the card-metadata key carrying the
	// tier id a card is pinned to after two failures on its previous tier.
	IssueMetadataKeyPinnedTierID = "pinned_tier_id"

	// tierFailureCountKeyPrefix prefixes the per-tier failure counter key.
	tierFailureCountKeyPrefix = "tier_failures_"
)

// tierFailureCountKey returns the metadata key tracking failures on tierID.
func tierFailureCountKey(tierID string) string {
	return tierFailureCountKeyPrefix + tierID
}

// pinnedTierIDFromIssue reads the pinned tier id from a card's metadata.
// Returns "" when the card is not pinned.
func pinnedTierIDFromIssue(issue db.Issue) string {
	md := util.JSONObjectOrEmpty(issue.Metadata)
	if v, ok := md[IssueMetadataKeyPinnedTierID].(string); ok {
		return v
	}
	return ""
}

// tierFailureCountFromIssue reads the failure count for tierID from a card's
// metadata. Missing or non-numeric values read as 0.
func tierFailureCountFromIssue(issue db.Issue, tierID string) int {
	md := util.JSONObjectOrEmpty(issue.Metadata)
	v, ok := md[tierFailureCountKey(tierID)]
	if !ok {
		return 0
	}
	switch n := v.(type) {
	case float64:
		return int(n)
	case int:
		return n
	case int64:
		return int(n)
	}
	return 0
}

// setIssueMetadataKey writes a single metadata key on an issue, best-effort.
func (s *TaskService) setIssueMetadataKey(ctx context.Context, issueID, workspaceID pgtype.UUID, key string, value any) {
	if s == nil || s.Queries == nil {
		return
	}
	raw, err := json.Marshal(value)
	if err != nil {
		return
	}
	_, err = s.Queries.SetIssueMetadataKey(ctx, db.SetIssueMetadataKeyParams{
		ID:          issueID,
		WorkspaceID: workspaceID,
		Key:         key,
		Value:       raw,
	})
	if err != nil {
		// Best-effort: pinning must never fail a run.
		_ = err
	}
}

// deleteIssueMetadataKey removes a single metadata key from an issue.
func (s *TaskService) deleteIssueMetadataKey(ctx context.Context, issueID, workspaceID pgtype.UUID, key string) {
	if s == nil || s.Queries == nil {
		return
	}
	_, _ = s.Queries.DeleteIssueMetadataKey(ctx, db.DeleteIssueMetadataKeyParams{
		ID:          issueID,
		WorkspaceID: workspaceID,
		Key:         key,
	})
}

// applyCardTierPinToOverride folds a card's pinned tier (if any) into the
// trigger override so the run resolves to it. A caller-supplied explicit
// tier always wins.
func applyCardTierPinToOverride(issue db.Issue, override TierTriggerOverride) TierTriggerOverride {
	if override.TierID.Valid {
		return override
	}
	pinned := pinnedTierIDFromIssue(issue)
	if pinned == "" {
		return override
	}
	u, err := util.ParseUUID(pinned)
	if err != nil {
		return override
	}
	override.TierID = u
	return override
}

// recordCardTierFailure increments the per-tier failure counter for the card
// and, once a tier has failed twice, pins the card to nextTierID. It is
// called from the failover path after a successful hand-off.
func (s *TaskService) recordCardTierFailure(ctx context.Context, issue db.Issue, failedTierID, nextTierID string) {
	if failedTierID == "" {
		return
	}
	count := tierFailureCountFromIssue(issue, failedTierID) + 1
	s.setIssueMetadataKey(ctx, issue.ID, issue.WorkspaceID, tierFailureCountKey(failedTierID), count)
	if count >= 2 && nextTierID != "" {
		s.setIssueMetadataKey(ctx, issue.ID, issue.WorkspaceID, IssueMetadataKeyPinnedTierID, nextTierID)
	}
}

// unpinCardTierOnRecovery clears a card's pinned tier when a run on that tier
// completes successfully.
func (s *TaskService) unpinCardTierOnRecovery(ctx context.Context, issue db.Issue, tierID string) {
	pinned := pinnedTierIDFromIssue(issue)
	if pinned == "" || pinned != tierID {
		return
	}
	s.deleteIssueMetadataKey(ctx, issue.ID, issue.WorkspaceID, IssueMetadataKeyPinnedTierID)
}

var _ = fmt.Sprintf
