package daemon

// Machine status inject (M-832).
//
// Renders a compact scoped machine_status prompt block from the claim-delivered
// Task.MachineStatus (this task's own runtime/host plus active workspace-level
// alerts). No fetch: the server assembles the payload at claim time. Failure
// contract matches owner_status: an empty block means the part is not sent, and
// the part report always explains why.
//
// The cursor is keyed on the sorted issues[] array only (never last_seen_at /
// load1 / disk_free_gb jitter), so unchanged healthy delta turns omit the
// part and an alert appearing or clearing emits exactly one delta update.

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"sort"
	"strings"

	"github.com/multica-ai/multica/server/internal/daemon/initctx"
)

// machineStatusCursorKey is the ContextCursor key this part is tracked under.
// It holds a hash of the sorted issues[] array (M-832 verdict).
const machineStatusCursorKey = "machine_status"

// machineStatusInject is the claim-time machine-status result.
type machineStatusInject struct {
	Block      string
	IssuesHash string
	Part       initctx.PartReport
}

// machineStatusInjectPrompt renders the machine-status block from the task's
// claim-delivered payload. Block is "" when the payload is absent or has
// nothing to report; the caller simply does not add the prompt option.
func machineStatusInjectPrompt(ctx context.Context, task Task, logger *slog.Logger) machineStatusInject {
	ms := task.MachineStatus
	if ms == nil {
		return machineStatusInject{Part: initctx.PartReport{
			Part:     initctx.PartMachineStatus,
			Measured: true,
			Note:     "machine status not delivered by this server (older server or assembly failed)",
		}}
	}
	block := renderMachineStatusBlock(ms)
	hash := machineStatusIssuesHash(ms)
	return machineStatusInject{
		Block:      block,
		IssuesHash: hash,
		Part: initctx.PartReport{
			Part:     initctx.PartMachineStatus,
			Tokens:   initctx.EstimateBytes(len(block)),
			Measured: true,
			Note:     fmt.Sprintf("machine status: runtime=%s status=%s issues=%d", ms.RuntimeID, ms.Status, len(ms.Issues)),
		},
	}
}

// machineStatusPartPlan is the gating decision for the machine-status part.
type machineStatusPartPlan struct {
	Mode   string
	Omit   bool
	Reused bool
}

// planMachineStatusPart decides what this turn does with the machine-status
// part, mirroring planOwnerStatusPart.
func planMachineStatusPart(task Task, block, issuesHash string, deltaMode bool) machineStatusPartPlan {
	mode := "init"
	if deltaMode {
		mode = "delta"
	}
	if block == "" || !deltaMode || machineStatusSendOnDeltaTurn(task, issuesHash) {
		return machineStatusPartPlan{Mode: mode}
	}
	return machineStatusPartPlan{Mode: mode, Omit: true, Reused: true}
}

// machineStatusSendOnDeltaTurn reports whether a delta turn must re-send the
// machine-status block. Re-sent when the issues hash changed since the
// committed turn, or on an ask/plan resume.
func machineStatusSendOnDeltaTurn(task Task, issuesHash string) bool {
	if issuesHash == "" {
		return false
	}
	if task.TriggerEvidenceKind == "question_answer" || task.TriggerEvidenceKind == "plan_verdict" {
		return true
	}
	return task.ContextCursor[machineStatusCursorKey] != issuesHash
}

// machineStatusIssueKey is the alert-identity projection used for hashing so
// disk_free jitter does not churn the cursor (M-832 review blocker 2).
type machineStatusIssueKey struct {
	Kind      string `json:"kind"`
	DaemonID  string `json:"daemon_id,omitempty"`
	RuntimeID string `json:"runtime_id,omitempty"`
	DiskMount string `json:"disk_mount,omitempty"`
	Reason    string `json:"reason,omitempty"`
}

// machineStatusIssuesHash computes a stable hash of the sorted issues[] array.
// Only alert identity is hashed (never DiskFreeGB / timestamps) so a disk
// fluctuation below/above threshold does not re-trigger a delta turn; an alert
// appearing or clearing (set change) does.
func machineStatusIssuesHash(ms *TaskMachineStatusData) string {
	if ms == nil || len(ms.Issues) == 0 {
		// Still track an empty marker so appear/clear emits a delta.
		return initctx.Hash("[]")
	}
	keys := make([]machineStatusIssueKey, 0, len(ms.Issues))
	for _, iss := range ms.Issues {
		keys = append(keys, machineStatusIssueKey{
			Kind:      iss.Kind,
			DaemonID:  iss.DaemonID,
			RuntimeID: iss.RuntimeID,
			DiskMount: iss.DiskMount,
			Reason:    iss.Reason,
		})
	}
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].Kind != keys[j].Kind {
			return keys[i].Kind < keys[j].Kind
		}
		if keys[i].DaemonID != keys[j].DaemonID {
			return keys[i].DaemonID < keys[j].DaemonID
		}
		if keys[i].RuntimeID != keys[j].RuntimeID {
			return keys[i].RuntimeID < keys[j].RuntimeID
		}
		if keys[i].DiskMount != keys[j].DiskMount {
			return keys[i].DiskMount < keys[j].DiskMount
		}
		return keys[i].Reason < keys[j].Reason
	})
	b, err := json.Marshal(keys)
	if err != nil {
		return ""
	}
	return initctx.Hash(string(b))
}

// renderMachineStatusBlock renders the machine-status prompt block.
func renderMachineStatusBlock(ms *TaskMachineStatusData) string {
	if ms == nil {
		return ""
	}
	var sb strings.Builder
	sb.WriteString("## Machine Status\n\n")
	if ms.RuntimeID != "" {
		sb.WriteString(fmt.Sprintf("This runtime: %s (%s), status=%s", ms.Name, ms.RuntimeID, ms.Status))
		if ms.DiskFreeGB != nil {
			sb.WriteString(fmt.Sprintf(", disk_free=%.1fGB", *ms.DiskFreeGB))
		}
		if ms.DiskUsedPct != nil {
			sb.WriteString(fmt.Sprintf(", disk_used=%.1f%%", *ms.DiskUsedPct))
		}
		if ms.DiskMount != "" {
			sb.WriteString(" on " + ms.DiskMount)
		}
		if ms.Load1 != nil {
			sb.WriteString(fmt.Sprintf(", load1=%.2f", *ms.Load1))
		}
		if ms.MemAvailGB != nil {
			sb.WriteString(fmt.Sprintf(", mem_avail=%.1fGB", *ms.MemAvailGB))
		}
		sb.WriteString(".\n")
	}
	if ms.ServerVersion != "" {
		sb.WriteString("Server version: " + ms.ServerVersion + "\n")
	}
	if len(ms.Issues) > 0 {
		sb.WriteString("\nActive workspace issues:\n")
		for _, iss := range ms.Issues {
			sb.WriteString("- " + iss.Kind)
			if iss.RuntimeID != "" {
				sb.WriteString(" (runtime " + iss.RuntimeID + ")")
			}
			if iss.DiskMount != "" {
				sb.WriteString(" mount=" + iss.DiskMount)
			}
			if iss.DiskFreeGB != nil {
				sb.WriteString(fmt.Sprintf(" free=%.1fGB", *iss.DiskFreeGB))
			}
			if iss.Reason != "" {
				sb.WriteString(" reason=" + iss.Reason)
			}
			sb.WriteString("\n")
		}
	} else {
		sb.WriteString("\nNo active workspace issues.\n")
	}
	return sb.String()
}
