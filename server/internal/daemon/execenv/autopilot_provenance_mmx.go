package execenv

import (
	"encoding/json"
	"os"
	"path/filepath"
)

// stampAutopilotReuseMetadata records autopilot_id and autopilot_session_key
// in both .managed_env.json and .multica/daemon_task_context.json for
// non-local managed autopilot/wake envs so shouldReusePriorWorkdir can scope
// warm session reuse without touching upstream context.go (M-1209).
func stampAutopilotReuseMetadata(envRoot, workDir string, params PrepareParams) {
	if params.LocalWorkDir != "" || (params.Task.AutopilotSessionKey == "" && params.Task.AutopilotID == "") {
		return
	}
	path := filepath.Join(workDir, TaskContextMarkerRelPath)
	raw, err := os.ReadFile(path)
	if err != nil {
		return
	}
	var m map[string]any
	if json.Unmarshal(raw, &m) != nil || m["managed_by"] != TaskContextMarkerManagedBy {
		return
	}
	if params.Task.AutopilotID != "" {
		m["autopilot_id"] = params.Task.AutopilotID
	}
	if params.Task.AutopilotSessionKey != "" {
		m["autopilot_session_key"] = params.Task.AutopilotSessionKey
	}
	if data, err := json.MarshalIndent(m, "", "  "); err == nil {
		_ = os.WriteFile(path, data, 0o644)
	}
	if params.Task.IssueID != "" || params.Task.ChatSessionID != "" || params.Task.DocID != "" {
		return
	}
	if err := WriteManagedEnvProvenance(envRoot, ManagedEnvProvenance{
		WorkspaceID:         params.WorkspaceID,
		AgentID:             params.Task.AgentID,
		AutopilotID:         params.Task.AutopilotID,
		AutopilotSessionKey: params.Task.AutopilotSessionKey,
	}); err != nil {
		// Non-fatal: missing provenance only costs session reuse on next tick.
		return
	}
}
