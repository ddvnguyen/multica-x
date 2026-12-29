package handler

func init() {
	// M-1240: classify fork-owned tables for workspace teardown.
	workspaceDeletionManifest["mmx_task_intake"] = workspaceDelete
	workspaceDeletionManifest["mmx_run_score"] = workspaceDelete
}
