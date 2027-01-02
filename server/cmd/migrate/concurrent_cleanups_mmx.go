package main

func init() {
	// M-1240: register fork-owned concurrent index cleanups.
	entries := map[string]string{
		"1007_mmx_task_intake_tier_idx":                        "mmx_task_intake_tier_idx",
		"1008_mmx_run_score_issue_idx":                         "mmx_run_score_issue_idx",
		"1009_mmx_run_score_workspace_idx":                     "mmx_run_score_workspace_idx",
		"1010_mmx_run_score_complexity_idx":                    "mmx_run_score_complexity_idx",
		"1011_mmx_run_score_created_idx":                       "mmx_run_score_created_idx",
		"1014_mmx_retro_event_issue_idx":                       "mmx_retro_event_issue_idx",
		"1017_activity_log_agent_workspace_action_created_idx": "activity_log_agent_workspace_action_created_idx",
		"1018_mmx_run_score_workspace_created_idx":             "mmx_run_score_workspace_created_idx",
	}
	for version, index := range entries {
		concurrentIndexCleanups[version] = index
		preMigrationHooks[version] = cleanupInvalidConcurrentIndexHook(index)
	}
}
