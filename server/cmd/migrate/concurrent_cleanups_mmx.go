package main

func init() {
	// M-1240: register fork-owned concurrent index cleanups.
	concurrentIndexCleanups["999_mmx_task_intake_tier_idx"] = "mmx_task_intake_tier_idx"
	concurrentIndexCleanups["1001_mmx_run_score_issue_idx"] = "mmx_run_score_issue_idx"
	concurrentIndexCleanups["1002_mmx_run_score_workspace_idx"] = "mmx_run_score_workspace_idx"
	concurrentIndexCleanups["1003_mmx_run_score_complexity_idx"] = "mmx_run_score_complexity_idx"
	concurrentIndexCleanups["1004_mmx_run_score_created_idx"] = "mmx_run_score_created_idx"
}
