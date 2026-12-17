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

// ownerStatusCursorKey is the ContextCursor key this part is tracked under. It
// holds the presence STATE ("online"/"offline"), not a hash of the rendered
// block: the block also carries a timestamp, so hashing it would make every
// turn look changed and defeat the delta omission (M-831 review).
const ownerStatusCursorKey = "owner_status"

// ownerStatusInject is the claim-time owner-presence result: the rendered
// block (empty when the part is not sent), the presence state it was rendered
// from (the cursor value), and the part report for the run row.
type ownerStatusInject struct {
	Block string
	State string
	Part  initctx.PartReport
}

// ownerStatusInjectPrompt fetches Owner presence and renders the init-context
// block for this run. Block is "" when the seam is off, the workspace ref is
// missing, or anything went wrong — the caller simply does not add the prompt
// option.
//
// The part report is returned on EVERY path, including empty ones, so the run
// row always says which outcome happened.
func ownerStatusInjectPrompt(ctx context.Context, baseURL string, task Task, logger *slog.Logger) ownerStatusInject {
	if strings.TrimSpace(baseURL) == "" {
		return ownerStatusInject{Part: initctx.PartReport{
			Part:     initctx.PartOwnerStatus,
			Measured: true,
			Note:     "MOCT seam is off on this daemon (no moct base URL); owner status not fetched",
		}}
	}
	params, ok := moctScopeParams(task)
	if !ok {
		return ownerStatusInject{Part: initctx.PartReport{
			Part:     initctx.PartOwnerStatus,
			Measured: true,
			Note:     "task carries no workspace identity, so owner presence cannot be scoped",
		}}
	}
	client, err := moct.NewClient(moct.Config{BaseURL: strings.TrimSpace(baseURL)})
	if err != nil {
		if logger != nil {
			logger.Warn("owner_status: failed to construct moct client", "error", err)
		}
		return ownerStatusInject{Part: initctx.PartReport{
			Part:     initctx.PartOwnerStatus,
			Measured: true,
			Note:     fmt.Sprintf("owner status fetch skipped: moct client construction failed: %v", err),
		}}
	}
	presence, err := client.Presence(ctx, params.WorkspaceID)
	if err != nil {
		if logger != nil {
			logger.Warn("owner_status: presence fetch failed", "error", err)
		}
		return ownerStatusInject{Part: initctx.PartReport{
			Part:     initctx.PartOwnerStatus,
			Measured: true,
			Note:     fmt.Sprintf("owner status fetch failed: %v", err),
		}}
	}
	block := renderOwnerStatusBlock(presence)
	state, since := "", ""
	if presence != nil {
		state, since = presence.State, presence.Since
	}
	return ownerStatusInject{
		Block: block,
		State: state,
		Part: initctx.PartReport{
			Part:     initctx.PartOwnerStatus,
			Tokens:   initctx.EstimateBytes(len(block)),
			Measured: true,
			Note:     fmt.Sprintf("owner presence: state=%s since=%s", state, since),
		},
	}
}

// ownerStatusPartPlan is the gating decision for the owner-status part on one
// turn: the mode the run row records, whether the option is dropped from this
// prompt's build, and whether the part therefore reads as reused.
type ownerStatusPartPlan struct {
	Mode   string
	Omit   bool
	Reused bool
}

// planOwnerStatusPart decides what this turn does with the owner-status part
// (M-831 review). It lives here, rather than inline at the claim site, so the
// init/delta rule is testable without standing up a whole claim:
//
//   - an init turn (or a cold rebuild, which composes in init mode) always
//     sends it;
//   - a delta turn sends it only when ownerStatusSendOnDeltaTurn says so, and
//     otherwise omits it from the prompt and marks it reused;
//   - a turn with no block has nothing to send either way, but still carries
//     the mode so the run row says which layer composed this prompt.
func planOwnerStatusPart(task Task, block, state string, deltaMode bool) ownerStatusPartPlan {
	mode := "init"
	if deltaMode {
		mode = "delta"
	}
	if block == "" || !deltaMode || ownerStatusSendOnDeltaTurn(task, state) {
		return ownerStatusPartPlan{Mode: mode}
	}
	return ownerStatusPartPlan{Mode: mode, Omit: true, Reused: true}
}

// ownerStatusSendOnDeltaTurn reports whether a delta turn must re-send the
// owner-presence block instead of omitting it as unchanged (M-831 review).
//
// A delta turn normally drops every part whose cursor value still matches, so
// the cached prefix stays stable. Owner presence is the one part whose VALUE
// changes what the agent should do next, so it is re-sent when:
//
//   - the state flipped since the committed turn (online <-> offline), or
//   - this turn resumes a parked ask/plan, where the agent is about to decide
//     whether to ask the Owner again and must not act on a stale reachability
//     fact.
//
// An empty state means the fetch degraded, so there is nothing to send.
func ownerStatusSendOnDeltaTurn(task Task, state string) bool {
	if state == "" {
		return false
	}
	if task.TriggerEvidenceKind == "question_answer" || task.TriggerEvidenceKind == "plan_verdict" {
		return true
	}
	return task.ContextCursor[ownerStatusCursorKey] != state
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
			sb.WriteString("Online since: " + p.Since + ".\n")
		}
		sb.WriteString("\nYou may use the native `ask` tool to get a human decision if needed.\n")
	} else {
		sb.WriteString("The workspace Owner is **offline** (state: " + p.State + ").\n")
		sb.WriteString("You may still use the native `ask` tool when you need a human decision — the Owner will not answer immediately, so the question waits for their return.\n")
		sb.WriteString("Proceed autonomously as much as possible using your best judgment and recorded Owner decisions; the Architect is woken periodically (every 2–4 hours) to support engineers while the Owner is offline.\n")
	}
	return sb.String()
}
