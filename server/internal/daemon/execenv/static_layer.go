package execenv

// S4 (M-668): the shared static prompt layer.
//
// The runtime brief mixes two kinds of text: rules that are the same for
// every task in this workspace on this machine (the header, the
// background-task contract, the workspace context, the command catalogue,
// the formatting and mention rules, the output rules) and text that changes
// per agent, per issue or per run (identity, repositories, project,
// instruction precedence, workflow, turn-end contract, sub-issue rules,
// skills, the squad-leader block and the final-results wording). Only the
// first kind can be a provider prompt-cache prefix shared by two sessions in
// different workdirs — a byte difference anywhere before the end of a block
// invalidates the cache for everything after it.
//
// So the workspace-static sections move out of CLAUDE.md into one file
// written per task env root, passed to Claude Code with
// --append-system-prompt-file and paired with
// --exclude-dynamic-system-prompt-sections (Claude Code's own cwd /
// git-status banner would otherwise differ between two workdirs and break the
// same prefix). What stays in CLAUDE.md is the per-agent / per-issue /
// per-run remainder, so a subagent (which does not inherit the appended
// system prompt) still reads the agent identity and the workflow it needs,
// plus writeSubagentSafety's repeat of the /tmp, ask/plan and never-`done`
// rules (Architect review fix 2 on #424).
//
// The byte-identical guarantee is a property of the INPUT, not of the
// renderer: StaticLayerInputForTask is the only way to build a
// StaticLayerInput, and it copies only fields that are identical for two
// agents and two issues in one workspace on this machine. BuildStaticLayer
// takes nothing else, so a per-task value has no path into the layer.
// TestStaticLayerIsContextFree is the guard: it renders two distinct full
// task contexts (two agents, two issues) and asserts identical bytes.
//
// Two per-session values do enter: the task kind and the chat channel type.
// classifyTask deliberately ignores the trigger (MUL-5377), so the kind is
// fixed for one resumed session, and a channel is fixed for one chat
// session; both keep the layer stable where it matters — across two agents
// and two issues. The Output section depends on them, and a single
// issue-shaped layer handed to a chat session would tell it to post an issue
// comment. Cache families are therefore per kind, which is harmless: the
// family hash includes the layer, so two different layers can never be
// mistaken for one cached prefix.
//
// Off switch: MULTICA_CLAUDE_STATIC_LAYER=off restores the pre-S4 brief
// (every section back in CLAUDE.md, no CLI flags). Reversal costs no
// migration.

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/multica-ai/multica/server/internal/daemon/initctx"
)

// staticLayerEnv is the daemon off-switch for the S4 split.
const staticLayerEnv = "MULTICA_CLAUDE_STATIC_LAYER"

// staticLayerFile is the file name under the task env root. It lives outside
// the workdir so it never appears in the user's checkout or a worktree's git
// status.
const staticLayerFile = "runtime-static-layer.md"

// StaticLayerProvider reports whether a provider gets the L1 split. Claude Code
// is the only backend with both flags verified (M-668); every other runtime
// keeps its existing single-file brief.
func StaticLayerProvider(provider string) bool {
	return provider == "claude"
}

// StaticLayerDisabled reports whether the operator turned the split off.
func StaticLayerDisabled() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv(staticLayerEnv))) {
	case "off", "0", "false", "disabled", "no":
		return true
	default:
		return false
	}
}

// StaticLayerInput is the workspace-static data the layer renders. Build it
// with StaticLayerInputForTask: the fields are unexported on purpose, so the
// daemon cannot put a per-task value into the layer by hand, and the only
// exported constructor copies the subset that is identical for two agents and
// two issues in one workspace.
type StaticLayerInput struct {
	kind            taskKind
	chatChannelType string
	// desktop is this machine's runtime brief flavour, not an agent trait:
	// every task on one daemon shares it.
	desktop          bool
	docsEnabled      bool
	agentQuestions   bool
	workspaceContext string
	statuses         []IssueStatusForEnv
	statusesOmitted  int
}

// StaticLayerInputForTask extracts the workspace-static subset of ctx. Adding
// a field here is how a section joins the layer — never by reading ctx in
// BuildStaticLayer, which has none.
func StaticLayerInputForTask(ctx TaskContextForEnv) StaticLayerInput {
	return StaticLayerInput{
		kind:             classifyTask(ctx),
		chatChannelType:  ctx.ChatChannelType,
		desktop:          ctx.IsFreebuffDesktop,
		docsEnabled:      ctx.DocsEnabled,
		agentQuestions:   ctx.AgentQuestionsEnabled && classifyTask(ctx) == kindIssue,
		workspaceContext: ctx.WorkspaceContext,
		statuses:         ctx.IssueStatuses,
		statusesOmitted:  ctx.IssueStatusesOmitted,
	}
}

// BuildStaticLayer renders L1: every brief section that is byte-identical for
// every task in one workspace on this machine. It deliberately takes no task
// context — that is what makes two sessions in different workdirs share a
// cache prefix.
func BuildStaticLayer(input StaticLayerInput) string {
	var b strings.Builder
	writeHeader(&b, input.desktop)
	// Only Claude Code gets the layer (see StaticLayerProvider), so the
	// provider-specific task-safety branch cannot fire here.
	writeBackgroundTaskSafetySlim(&b, "claude")
	writeWorkspaceContextText(&b, input.workspaceContext)
	if input.kind == kindQuickCreate {
		writeAvailableCommandsQuickCreate(&b)
	} else {
		// workflowPointer=true: one issue can follow a project workflow and
		// the next cannot, so the layer always lists the workspace catalog
		// and names the per-turn [Project workflow] block as the override
		// (writeWorkflowStatusPointer).
		writeCommandsCatalogue(&b, input.desktop, input.docsEnabled, input.statuses, input.statusesOmitted, false, false, true, input.agentQuestions)
	}
	writeShellSafety(&b, input.kind)
	writeIssueBodyFormatting(&b)
	if input.kind == kindIssue {
		writeCommentFormatting(&b, input.desktop)
		writeMentions(&b, input.desktop, input.docsEnabled, input.kind)
	}
	writeAlwaysUseCLI(&b)
	writeOutputStatic(&b, input)
	return b.String()
}

// StaticLayerSHA256 fingerprints the rendered layer, so a run row can prove two
// sessions were handed the same prefix without a provider key.
func StaticLayerSHA256(input StaticLayerInput) string {
	return initctx.Hash(BuildStaticLayer(input))
}

// StaticLayerPath is where the layer for a task env root is written.
func StaticLayerPath(rootDir string) string {
	if rootDir == "" {
		return ""
	}
	return filepath.Join(rootDir, staticLayerFile)
}

// WriteStaticLayer writes the layer under the task env root and returns its
// path. An empty rootDir means there is no daemon-owned directory to write to
// (a legacy reuse path), so the caller keeps the single-file brief.
func WriteStaticLayer(rootDir string, input StaticLayerInput) (string, error) {
	path := StaticLayerPath(rootDir)
	if path == "" {
		return "", nil
	}
	if err := os.WriteFile(path, []byte(BuildStaticLayer(input)), 0o644); err != nil {
		return "", fmt.Errorf("write static layer: %w", err)
	}
	return path, nil
}
