package service

import (
	"testing"
	"time"
)

// TestShouldLogClaimFenceRateLimits pins the dedupe behind the M-769 line: the
// daemon re-attempts a fenced claim every few seconds, so the same queued task
// must not produce a line per poll, while a task that keeps waiting must still
// be reported again later and each task must be tracked separately.
func TestShouldLogClaimFenceRateLimits(t *testing.T) {
	s := &TaskService{}
	now := time.Now()

	if !s.shouldLogClaimFence("task-a", now) {
		t.Fatal("first report for a queued task was dropped")
	}
	if s.shouldLogClaimFence("task-a", now.Add(time.Second)) {
		t.Fatal("re-report inside the interval was allowed")
	}
	if !s.shouldLogClaimFence("task-b", now) {
		t.Fatal("a different queued task was suppressed by another task's stamp")
	}
	if !s.shouldLogClaimFence("task-a", now.Add(claimFenceLogInterval)) {
		t.Fatal("a task still waiting after the interval was not reported again")
	}
}

// TestShouldLogClaimFencePrunesStaleEntries keeps the dedupe map bounded: a
// long-lived daemon sees queued tasks come and go, and nothing else deletes
// their stamps.
func TestShouldLogClaimFencePrunesStaleEntries(t *testing.T) {
	s := &TaskService{}
	start := time.Now()
	for i := 0; i < claimFenceLogMapCap; i++ {
		s.shouldLogClaimFence(string(rune('a'+i%26))+time.Duration(i).String(), start)
	}
	if len(s.claimFenceLoggedAt) < claimFenceLogMapCap {
		t.Fatalf("setup wrote %d entries, want at least %d", len(s.claimFenceLoggedAt), claimFenceLogMapCap)
	}
	// Long after the interval every existing stamp is stale, so the next
	// insert must prune instead of growing past the cap.
	s.shouldLogClaimFence("fresh", start.Add(2*claimFenceLogInterval))
	if len(s.claimFenceLoggedAt) > claimFenceLogMapCap {
		t.Fatalf("dedupe map grew to %d entries, want cap %d", len(s.claimFenceLoggedAt), claimFenceLogMapCap)
	}
}
