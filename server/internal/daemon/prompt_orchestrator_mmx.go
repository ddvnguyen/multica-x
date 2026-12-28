package daemon

import (
	"fmt"
	"strings"
)

// buildOrchestratorWakePrompt renders the prompt for a direct
// mmx_orchestrator_wake task (no issue_id, no autopilot_run_id).
func buildOrchestratorWakePrompt(task Task) string {
	var b strings.Builder
	b.WriteString("You are the workspace Orchestrator processing a coalesced wake batch.\n\n")
	if strings.TrimSpace(task.OrchestratorWakeBatch) != "" {
		b.WriteString(strings.TrimSpace(task.OrchestratorWakeBatch))
		b.WriteString("\n\n")
	} else {
		fmt.Fprintf(&b, "Task ID: %s\nNo eligible pending wake items were found at claim time; verify batch state with `orchestrator_wake_batch` (or `multica wake batch list`).\n\n", task.ID)
	}
	b.WriteString("Process the items above in priority order (urgent > high > medium > low), then record each disposition via `orchestrator_wake_batch` (`ack`, `defer`, or `escalate`). Do not create issue wakeups.")
	return b.String()
}
