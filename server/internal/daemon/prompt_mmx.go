package daemon

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/multica-ai/multica/server/internal/daemon/execenv"
)

// assigneeHandbackInstruction tells a wakeup/delegated run on another agent's
// card how to hand the card back explicitly (M-1300).
const assigneeHandbackInstruction = "When finished on a card assigned to another agent, @mention the assignee in your final comment to hand back."

// maxConsecutiveDeltaTurns bounds how many resumed turns may compose in delta
// mode before forcing a full re-init. Provider-side compaction can silently
// drop earlier memory/decision blocks the cursor still treats as seen, and a
// session resumed every few hours would otherwise never re-init on the idle
// bound alone. Ten keeps the token win of delta turns while bounding the drift
// of a long-lived session.
const maxConsecutiveDeltaTurns = 10

// deltaTurnsCursorKey tracks the consecutive delta-turn count inside the
// existing session_context_cursor part map, so no migration or claim change is
// needed: the server already persists opaque (part, hash) rows. The value is a
// base-10 count; absent or unparseable reads as zero.
const deltaTurnsCursorKey = "delta_turns"

// sessionStartCursorKey tracks when the current init/delta run of turns began,
// as RFC3339 in the same cursor map. A session older than sessionAgeBound
// re-inits even when every resume was recent, which is the conservative
// fallback the plan asks for on providers without compaction hooks. Absent on
// pre-change cursors, which then rely on the turn-count cap until their next
// init writes it.
const sessionStartCursorKey = "session_start"

// sessionAgeBound caps the total age of one init/delta run of turns. It
// matches the existing idle bound so a session resumed every few hours still
// re-inits on age after the same interval that an idle session re-inits on.
const sessionAgeBound = 6 * time.Hour

// composerDeltaMode reports whether this run should compose its turn-prompt
// layer in delta mode (M-830). It is the single decision point shared by the
// daemon and the prompt builder, so the two never disagree about whether a
// part is sent or reused.
func composerDeltaMode(task Task) bool {
	if !task.ContextComposerDelta {
		return false
	}
	if task.PriorSessionID == "" {
		return false
	}
	if task.PriorSessionResumeUnavailable {
		return false
	}
	if len(task.ContextCursor) == 0 {
		return false
	}
	// Part set changed since the committed turn -> init.
	// "memory" and "owner_status" are tracked separately from the turn-prompt
	// part set: they are claim-scoped blocks whose own omission rules decide
	// whether they are sent, so their presence in the cursor must not be read
	// as a part-set change (M-830, M-831). The delta bookkeeping keys below
	// are likewise excluded: they bound delta runs, they are not prompt parts.
	current := currentTurnPromptPartKeys(task)
	for k := range task.ContextCursor {
		if k == "memory" || k == ownerStatusCursorKey || k == machineStatusCursorKey || k == deltaTurnsCursorKey || k == sessionStartCursorKey {
			continue
		}
		if !current[k] {
			return false
		}
	}
	for k := range current {
		if _, ok := task.ContextCursor[k]; !ok {
			return false
		}
	}
	// Too many consecutive delta turns -> init. Absent or unparseable counts
	// as zero so pre-change cursors keep working until their next init.
	if n, err := strconv.Atoi(strings.TrimSpace(task.ContextCursor[deltaTurnsCursorKey])); err == nil {
		if n >= maxConsecutiveDeltaTurns {
			return false
		}
	}
	// Session run older than the age bound -> init. Absent or unparseable
	// starts do not force init, so old cursors rely on the turn-count cap.
	if start := strings.TrimSpace(task.ContextCursor[sessionStartCursorKey]); start != "" {
		if t, err := time.Parse(time.RFC3339, start); err == nil {
			if time.Since(t) > sessionAgeBound {
				return false
			}
		}
	}
	// Session older than 6h -> init.
	if ended := strings.TrimSpace(task.PriorSessionEndedAt); ended != "" {
		if t, err := time.Parse(time.RFC3339, ended); err == nil {
			if time.Since(t) > 6*time.Hour {
				return false
			}
		}
	}
	return true
}

// nextDeltaCursorMeta advances the delta bookkeeping keys for the cursor this
// run commits. An init run restarts the run of turns at zero from now; a delta
// run increments the previous count and keeps its start, seeding both from
// now when the previous cursor predates them. Pure so the commit site and the
// tests share one rule.
func nextDeltaCursorMeta(prev map[string]string, wasDelta bool, now time.Time) (deltaTurns, sessionStart string) {
	now = now.UTC()
	if !wasDelta {
		return "0", now.Format(time.RFC3339)
	}
	n := 0
	if raw := strings.TrimSpace(prev[deltaTurnsCursorKey]); raw != "" {
		if parsed, err := strconv.Atoi(raw); err == nil && parsed >= 0 {
			n = parsed
		}
	}
	start := strings.TrimSpace(prev[sessionStartCursorKey])
	if _, err := time.Parse(time.RFC3339, start); err != nil {
		start = now.Format(time.RFC3339)
	}
	return strconv.Itoa(n + 1), start
}

// currentTurnPromptPartKeys returns the set of non-empty turn-prompt parts
// (excluding memory, which is tracked separately) present on this turn.
func currentTurnPromptPartKeys(task Task) map[string]bool {
	keys := map[string]bool{}
	if buildProjectWorkflowBlock(task) != "" {
		keys["workflow"] = true
	}
	if buildIssueDecisionRecordsBlock(task) != "" {
		keys["decision_records"] = true
	}
	if buildParentIssueBlock(task) != "" {
		keys["parent"] = true
	}
	return keys
}

// freebuffDesktopScope is an opaque reuse key; incomplete identity fails
// closed to one task. Account and model separation is also enforced by the
// bridge's account state directory and selected model.
func freebuffDesktopScope(task Task) string {
	surface, id := "task", task.ID
	if task.InitiatorID != "" && task.WorkspaceID != "" && task.AgentID != "" {
		if task.ChatSessionID != "" {
			surface, id = "chat", task.ChatSessionID
		} else if task.IssueID != "" {
			surface, id = "issue", task.IssueID
		}
	}
	if id == "" {
		return ""
	}
	account := ""
	if task.Agent != nil {
		account = task.Agent.AccountID
	}
	raw, _ := json.Marshal([]string{task.WorkspaceID, task.AgentID, task.RuntimeID, account, task.InitiatorType, task.InitiatorID, surface, id})
	return fmt.Sprintf("%x", sha256.Sum256(raw))
}

func isFreebuffDesktopRuntime(path string, task Task) bool {
	if strings.HasPrefix(strings.ToLower(filepath.Base(path)), "freebuff-desktop") {
		return true
	}
	if task.Agent != nil {
		_, ok := task.Agent.CustomEnv["FREEBUFF_DESKTOP_URL"]
		return ok
	}
	return false
}

// correctionNoticeLine is the single M-604 line a corrected run carries: the
// signal to run the mmx inner loop. One line by the brief-cost rule — every
// added line must pay for itself, and this one fires only on correction runs.
const correctionNoticeLine = "You were corrected: run the `mmx` inner loop before you end."

// buildCorrectionNoticeBlock renders the M-604 correction line when the server
// flagged this run as starting from a correction (Task.WasCorrected). Empty
// for ordinary runs and for claims from old servers that never send the field.
func buildCorrectionNoticeBlock(task Task) string {
	if !task.WasCorrected {
		return ""
	}
	return correctionNoticeLine + "\n"
}

// buildReconciliationBlock renders the M-1100 failover reconciliation note:
// this run replaces a turn whose process exited mid-flight, so tool calls
// it started may or may not have taken effect. The note (built server-side
// from the failed run's evidence) names the prior session and the
// unfinished calls; the replacement must verify state before repeating
// side-effecting operations. Empty for ordinary runs and old servers.
func buildReconciliationBlock(task Task) string {
	note := strings.TrimSpace(task.ReconciliationNote)
	if note == "" {
		return ""
	}
	return "\n## Reconciliation needed (previous turn interrupted)\n" + note + "\n"
}

func buildIssueDecisionRecordsBlock(task Task) string {
	if task.IssueID == "" || task.ChatSessionID != "" {
		return ""
	}
	var b strings.Builder
	b.WriteString("\n## Owner Decision Records\n")
	issueCount, projectCount := 0, 0
	for _, record := range task.DecisionRecords {
		if record.Scope == "project" {
			projectCount++
		} else {
			issueCount++
		}
	}
	if issueCount > 0 {
		b.WriteString("### Issue decisions\n")
		b.WriteString("Follow these current Owner decisions for this issue.\n")
	}
	for _, record := range task.DecisionRecords {
		if record.Scope == "project" {
			continue
		}
		decided := strings.Join(strings.Fields(record.Decided), " ")
		writeDecisionPromptLine(&b, record, decided)
	}
	if projectCount > 0 {
		b.WriteString("### Project decisions\n")
		b.WriteString("These current Owner decisions apply across this project.\n")
		for _, record := range task.DecisionRecords {
			if record.Scope != "project" {
				continue
			}
			decided := strings.Join(strings.Fields(record.Decided), " ")
			writeDecisionPromptLine(&b, record, decided)
		}
	}
	b.WriteString("After each human comment or prompt, decide whether it resolves a question or sets direction. Record decisions with `multica issue decision add`, pairing the nearest preceding question/problem with the human resolution; skip acknowledgements and status checks. For an answered ask card, cite the system mirror comment that names the card in `--comment` — that is the recordable form of the Owner's answer, attributed to who answered. If a new decision conflicts with an active one without an explicit override, call native `ask` naming both and suggesting a resolution; keep the older active. Use `--supersedes` only when the human explicitly overrides it. Promote clearly general decisions with `--scope project`.\n")
	return b.String()
}

func writeDecisionPromptLine(b *strings.Builder, record DecisionRecordData, decided string) {
	problem := strings.Join(strings.Fields(record.Problem), " ")
	rationale := strings.Join(strings.Fields(record.Rationale), " ")
	fmt.Fprintf(b, "- [%s] ", record.ID)
	if problem != "" {
		fmt.Fprintf(b, "%s → ", problem)
	}
	b.WriteString(decided)
	if rationale != "" {
		fmt.Fprintf(b, " — %s", rationale)
	}
	// M-902: bounded verbatim Owner excerpt. The full quote lives in the
	// DB (readable via the CLI); the prompt carries at most 200 characters
	// so quotes cannot re-bloat Layer 2 on every turn.
	if excerpt := excerptOwnerQuote(record.OwnerQuote); excerpt != "" {
		fmt.Fprintf(b, " — Owner: %q", excerpt)
	}
	b.WriteByte('\n')
}

// ownerQuoteExcerptRunes caps the inline Owner quote at 200 characters.
const ownerQuoteExcerptRunes = 200

// excerptOwnerQuote collapses a verbatim Owner quote to single-spaced text
// capped at ownerQuoteExcerptRunes, with an ellipsis marker when truncated.
func excerptOwnerQuote(quote string) string {
	s := strings.Join(strings.Fields(quote), " ")
	if s == "" {
		return ""
	}
	if r := []rune(s); len(r) > ownerQuoteExcerptRunes {
		return string(r[:ownerQuoteExcerptRunes]) + "…"
	}
	return s
}

// WithFreebuffDesktop selects the Desktop-specific introduction without
// changing task content, identifiers, or prompts for other runtimes.
func WithFreebuffDesktop() PromptOption {
	return func(opts *promptOpts) { opts.freebuffDesktop = true }
}

// WithMoctInject hands BuildPrompt the MOCT memory block fetched for this
// claim (docs/moct-seam.md out-path 1). Unlike every other run-scoped block
// it is PREPENDED rather than appended: it is context the run has not seen
// before and the seam contract puts it ahead of the task's own instruction.
// The block is fetched once per claim, so a resumed session's retry sees the
// same memory instead of a second, possibly different, fetch.
func WithMoctInject(block string) PromptOption {
	return func(o *promptOpts) { o.moctInject = block }
}

// WithOwnerStatus hands BuildPrompt the owner-status prompt block fetched for
// this claim. Like the memory block it is PREPENDED rather than appended: the
// agent needs to know whether the Owner is reachable before deciding whether
// to ask or proceed autonomously.
func WithOwnerStatus(block string) PromptOption {
	return func(o *promptOpts) { o.ownerStatus = block }
}

// WithMachineStatus hands BuildPrompt the scoped machine-status prompt block
// fetched for this claim (M-832).
func WithMachineStatus(block string) PromptOption {
	return func(o *promptOpts) { o.machineStatus = block }
}

// WithComposerDeltaMode threads the turn-prompt mode computed once per prompt
// build through to the prompt builder. Every prompt build — the initial build,
// the clock-check rebuild, and the fresh-session retry — computes the mode
// from its own task state and threads that value, so a task mutation between
// two evaluations can never desync the daemon and prompt-builder decisions.
func WithComposerDeltaMode(delta bool) PromptOption {
	return func(o *promptOpts) { o.composerDelta, o.composerDeltaSet = delta, true }
}

// buildAskPlanResumePrompt renders the resumed run's prompt for an answer or
// plan verdict (S1-A1). The handoff note carries the human's reply; it is
// presented as the answer to the agent's own parked question/plan, and the
// run continues the same issue and session.
func buildAskPlanResumePrompt(task Task) string {
	var b strings.Builder
	b.WriteString("You are running as a local coding agent for a Multica workspace.\n\n")
	fmt.Fprintf(&b, "Your assigned issue ID is: %s\n\n", task.IssueID)
	if task.TriggerEvidenceKind == "plan_verdict" {
		b.WriteString("[PLAN VERDICT]\n")
	} else {
		b.WriteString("[ANSWER]\n")
	}
	if task.HandoffNote != "" {
		b.WriteString(strings.TrimSpace(task.HandoffNote))
		b.WriteString("\n\n")
	}
	b.WriteString("This run resumes the session that asked the question or proposed the plan; continue the task with the human's reply above. Start by running `multica issue get " + task.IssueID + " --output json` to confirm the current state, then proceed.\n")
	// M-327 threading survives the M-500 reorder: the inherited trigger
	// comment is only the reply routing, never a new instruction — the parked
	// run already read its body. Say so, so the run posts into the asking
	// thread without re-executing the old trigger.
	if task.TriggerCommentID != "" {
		b.WriteString(execenv.BuildWakeupReplyInstructions(task.IssueID, task.TriggerCommentID))
		b.WriteString("The comment that triggered the parked run was already addressed before it asked the question.\n")
	}
	return b.String()
}
