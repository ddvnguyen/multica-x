package daemon

import (
	"encoding/json"
	"strings"
	"time"

	"github.com/multica-ai/multica/server/internal/daemon/execenv"
)

// shouldReuseAutopilotWorkdir checks managed-env provenance and raw task
// context marker JSON for autopilot / orchestrator wake tasks that have no
// issue, chat, or doc ID (M-1209).
//
// When task.AutopilotSessionKey is set, both provenance and marker must match
// that exact key (allowing shared session groups like "group:orchestrator" to
// reuse across different autopilot IDs). When only task.AutopilotID is set,
// both provenance and marker must match that ID and carry NO session key,
// failing closed against group-scoped workdirs.
func shouldReuseAutopilotWorkdir(task Task, prov *execenv.ManagedEnvProvenance, markerData []byte) bool {
	var marker struct {
		AutopilotID         string `json:"autopilot_id"`
		AutopilotSessionKey string `json:"autopilot_session_key"`
	}
	if json.Unmarshal(markerData, &marker) != nil {
		return false
	}
	if task.AutopilotSessionKey != "" {
		return prov.AutopilotSessionKey == task.AutopilotSessionKey && marker.AutopilotSessionKey == task.AutopilotSessionKey
	}
	if task.AutopilotID == "" {
		return false
	}
	return prov.AutopilotSessionKey == "" && marker.AutopilotSessionKey == "" &&
		prov.AutopilotID == task.AutopilotID && marker.AutopilotID == task.AutopilotID
}

// shouldRetainAutopilotRunEnvRoot returns true when a terminal autopilot-run
// env root carries a non-empty autopilot_session_key in .managed_env.json and
// has not aged past GCTTL, so warm session reuse can pick it up on the next
// tick instead of GC reclaiming it immediately (M-1209). Unkeyed and fresh
// runs (no autopilot_session_key) continue to be cleaned immediately.
func (d *Daemon) shouldRetainAutopilotRunEnvRoot(taskDir string, result GCCheckResult) bool {
	if result.Status != "completed" || d.cfg.GCTTL <= 0 {
		return false
	}
	prov, err := execenv.ReadManagedEnvProvenance(taskDir)
	if err != nil || prov.ManagedBy != execenv.ManagedEnvProvenanceManagedBy ||
		strings.TrimSpace(prov.AutopilotSessionKey) == "" {
		return false
	}
	if meta, err := execenv.ReadGCMeta(taskDir); err == nil && meta != nil && !meta.CompletedAt.IsZero() {
		return time.Since(meta.CompletedAt) <= d.cfg.GCTTL
	}
	if !result.UpdatedAt.IsZero() {
		return time.Since(result.UpdatedAt) <= d.cfg.GCTTL
	}
	return false
}
