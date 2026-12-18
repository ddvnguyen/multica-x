package agent

import "testing"

// M-1008: last_context_tokens must come from the highest step index, not the
// largest step. A mid-run compaction (step 10 at 400K, step 15 at 90K) leaves
// a 90K session the next turn can resume; the maximum would force it fresh.
func TestAntigravityLastStepContextTokensPrefersHighestIndex(t *testing.T) {
	steps := map[int]TokenUsage{
		10: {InputTokens: 400000},
		15: {InputTokens: 80000, CacheReadTokens: 9000, CacheWriteTokens: 1000},
		12: {InputTokens: 200000},
	}
	if got := antigravityLastStepContextTokens(steps); got != 90000 {
		t.Fatalf("last step context = %d, want 90000 (highest step index)", got)
	}
	if got := antigravityLastStepContextTokens(nil); got != 0 {
		t.Fatalf("empty steps context = %d, want 0", got)
	}
	if got := antigravityLastStepContextTokens(map[int]TokenUsage{3: {InputTokens: 12345}}); got != 12345 {
		t.Fatalf("single step context = %d, want 12345", got)
	}
}
