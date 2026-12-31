package handler

import (
	"context"
	"encoding/json"
	"log/slog"

	"github.com/multica-ai/multica/server/internal/featureflags"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

type ghPullRequestReviewPayload struct {
	Action string `json:"action"`
	Review struct {
		ID    int64  `json:"id"`
		State string `json:"state"`
	} `json:"review"`
	PullRequest struct {
		Number int32 `json:"number"`
	} `json:"pull_request"`
	Repository struct {
		Owner struct {
			Login string `json:"login"`
		} `json:"owner"`
		Name string `json:"name"`
	} `json:"repository"`
	Installation struct {
		ID int64 `json:"id"`
	} `json:"installation"`
}

// handlePullRequestReviewEvent records PR-review retro events (APPROVED /
// CHANGES_REQUESTED) onto issues auto-linked to the PR. Best-effort: missing
// rows or installations are skipped silently.
func (h *Handler) handlePullRequestReviewEvent(ctx context.Context, body []byte) {
	if !featureflags.MmxRunScoringEnabled(ctx, h.FeatureFlags) {
		return
	}
	var p ghPullRequestReviewPayload
	if err := json.Unmarshal(body, &p); err != nil {
		slog.Warn("github: bad pull_request_review payload", "err", err)
		return
	}
	if p.Installation.ID == 0 || p.PullRequest.Number == 0 {
		return
	}
	state := p.Review.State
	if state != "approved" && state != "changes_requested" {
		return
	}
	insts, err := h.Queries.ListGitHubInstallationsByInstallationID(ctx, p.Installation.ID)
	if err != nil || len(insts) == 0 {
		return
	}
	for _, inst := range insts {
		pr, err := h.Queries.GetGitHubPullRequest(ctx, db.GetGitHubPullRequestParams{
			WorkspaceID: inst.WorkspaceID,
			RepoOwner:   p.Repository.Owner.Login,
			RepoName:    p.Repository.Name,
			PrNumber:    p.PullRequest.Number,
		})
		if err != nil {
			continue
		}
		issueIDs, err := h.Queries.ListIssueIDsForPullRequest(ctx, pr.ID)
		if err != nil {
			continue
		}
		h.recordMmxRetroOnPRReview(ctx, issueIDs, p.Review.ID, state)
	}
}
