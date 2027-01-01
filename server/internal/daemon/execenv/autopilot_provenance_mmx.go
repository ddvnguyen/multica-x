package execenv

import (
	"encoding/json"
	"os"
	"path/filepath"
)

// stampAutopilotReuseMetadata records autopilot_id and autopilot_session_key
// in .multica/daemon_task_context.json (and .managed_env.json when workspaceID
// is provided on Prepare) for non-local managed autopilot/wake envs so
// shouldReusePriorWorkdir keeps matching across Prepare and Reuse without
// touching upstream context.go (M-1209).
func stampAutopilotReuseMetadata(envRoot, workDir, workspaceID string, isLocal bool, task TaskContextForEnv) {
	if isLocal || (task.AutopilotSessionKey == "" && task.AutopilotID == "") {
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
	if task.AutopilotID != "" {
		m["autopilot_id"] = task.AutopilotID
	}
	if task.AutopilotSessionKey != "" {
		m["autopilot_session_key"] = task.AutopilotSessionKey
	}
	if data, err := json.MarshalIndent(m, "", "  "); err == nil {
		_ = os.WriteFile(path, data, 0o644)
	}
	if workspaceID == "" || task.IssueID != "" || task.ChatSessionID != "" || task.DocID != "" {
		return
	}
	_ = WriteManagedEnvProvenance(envRoot, ManagedEnvProvenance{
		WorkspaceID:         workspaceID,
		AgentID:             task.AgentID,
		AutopilotID:         task.AutopilotID,
		AutopilotSessionKey: task.AutopilotSessionKey,
	})
}
