package main

func init() {
	// M-1240: register fork-owned concurrent index cleanups.
	entries := map[string]string{
		"999_mmx_task_intake_tier_idx":      "mmx_task_intake_tier_idx",
		"1001_mmx_run_score_issue_idx":      "mmx_run_score_issue_idx",
		"1002_mmx_run_score_workspace_idx":  "mmx_run_score_workspace_idx",
		"1003_mmx_run_score_complexity_idx": "mmx_run_score_complexity_idx",
		"1004_mmx_run_score_created_idx":    "mmx_run_score_created_idx",
	}
	for version, index := range entries {
		concurrentIndexCleanups[version] = index
		preMigrationHooks[version] = cleanupInvalidConcurrentIndexHook(index)
	}
}
