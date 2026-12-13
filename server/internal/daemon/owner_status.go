package daemon

// Owner presence inject (M-831).
//
// Fetches the workspace Owner's online/offline state from moct-be at claim
// time and renders a short prompt block that tells the agent whether the
// Owner is reachable. The agent uses this to decide whether to ask a
// question via the native ask tool or proceed autonomously.
//
// Failure contract: moct-be down, slow, or 5xx degrades to an empty block
// (no inject) and a part report that says why. Never blocks a task.

import (
	"context"
	"fmt"
	"log/slog"
	"strings"

	"github.com/multica-ai/multica/server/internal/daemon/initctx"
	"github.com/multica-ai/multica/server/internal/moct"
)

// ownerStatusInjectPrompt fetches Owner presence and renders the init-context
// block for this run. Returns "" when the seam is off, the workspace ref is
// missing, or anything went wrong — the caller simply does not add the prompt
// option.
//
// The part report is returned on EVERY path, including empty ones, so the run
// row always says which outcome happened.
func ownerStatusInjectPrompt(ctx context.Context, baseURL string, task Task, logger *slog.Logger) (string, initctx.PartReport) {
	if strings.TrimSpace(baseURL) == "" {
		return "", initctx.PartReport{
			Part:     initctx.PartOwnerStatus,
			Measured: true,
			Note:     "MOCT seam is off on this daemon (no moct base URL); owner status not fetched",
		}
	}
	params, ok := moctScopeParams(task)
	if !ok {
		return "", initctx.PartReport{
			Part:     initctx.PartOwnerStatus,
			Measured: true,
			Note:     "task carries no workspace identity, so owner presence cannot be scoped",
		}
	}
	client, err := moct.NewClient(moct.Config{BaseURL: strings.TrimSpace(baseURL)})
	if err != nil {
		if logger != nil {
			logger.Warn("owner_status: failed to construct moct client", "error", err)
		}
		return "", initctx.PartReport{
			Part:     initctx.PartOwnerStatus,
			Measured: true,
			Note:     fmt.Sprintf("owner status fetch skipped: moct client construction failed: %v", err),
		}
	}
	presence, err := client.Presence(ctx, params.WorkspaceRef)
	if err != nil {
		if logger != nil {
			logger.Warn("owner_status: presence fetch failed", "error", err)
		}
		return "", initctx.PartReport{
			Part:     initctx.PartOwnerStatus,
			Measured: true,
			Note:     fmt.Sprintf("owner status fetch failed: %v", err),
		}
	}
	block := renderOwnerStatusBlock(presence)
	return block, initctx.PartReport{
		Part:     initctx.PartOwnerStatus,
		Tokens:   initctx.EstimateBytes(len(block)),
		Measured: true,
		Note:     fmt.Sprintf("owner presence: state=%s since=%s", presence.State, presence.Since),
	}
}

// renderOwnerStatusBlock renders the owner-status prompt block. The block is
// intentionally short (budget: 500 tokens) and actionable: it tells the agent
// whether the Owner is online so it can decide whether to ask or proceed.
func renderOwnerStatusBlock(p *moct.Presence) string {
	if p == nil {
		return ""
	}
	var sb strings.Builder
	sb.WriteString("## Owner Presence\n\n")
	if p.OwnerOnline() {
		sb.WriteString("The workspace Owner is **online** (state: " + p.State + ").\n")
		if p.Since != "" {
			sb.WriteString("Last heartbeat: " + p.Since + ".\n")
		}
		sb.WriteString("\nYou may use the native `ask` tool to get a human decision if needed.\n")
	} else {
		sb.WriteString("The workspace Owner is **offline** (state: " + p.State + ").\n")
		sb.WriteString("Do NOT use the `ask` tool — no human is available to respond.\n")
		sb.WriteString("Proceed autonomously using your best judgment.\n")
	}
	return sb.String()
}
