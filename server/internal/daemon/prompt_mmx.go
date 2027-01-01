package daemon

import (
	"strconv"
	"strings"
	"time"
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
