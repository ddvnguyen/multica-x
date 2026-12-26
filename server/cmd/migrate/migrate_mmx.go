package main

func init() {
	const (
		version = "992_agent_token_acting_record_idx"
		index   = "agent_token_acting_record_token_idx"
	)
	concurrentIndexCleanups[version] = index
	preMigrationHooks[version] = cleanupInvalidConcurrentIndexHook(index)
}
