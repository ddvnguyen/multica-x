package service

import (
	"context"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/multica-ai/multica/server/internal/util"
)

// Claim-fence visibility (M-769).
//
// ClaimAgentTask serializes tasks per (issue, agent): a queued task is
// unclaimable while another task of the same agent on the same issue is
// dispatched/running/waiting_local_directory (agent.sql, S1-A1 block). The
// claim path already recorded that as outcome=no_tasks with
// reason=candidates_unclaimed, but a counter cannot say WHICH run is being
// waited on — during the M-767 incident the only visible symptom was a queued
// run and "free" role-route slots, and the blocking run took ten minutes to
// find by hand.
//
// logClaimFence closes that gap for the daemon: it runs only on the rare
// candidates_unclaimed path (never on a healthy claim), names the blocking run
// when the cause is that fence, and reports each fenced queued task once per
// interval instead of once per poll. candidates_unclaimed also covers a lost
// race and the other SQL fences (runtime liveness, rebind, wakeup gate); those
// have no blocking run, so the lookup finds nothing and only the counter
// records the attempt.

const (
	// claimFenceLogAfter is the queue age before a fenced run is worth a line.
	// Below it, a second run racing a just-started first one is normal.
	claimFenceLogAfter = time.Minute
	// claimFenceLogInterval is the per-queued-task repeat interval. The daemon
	// re-attempts a claim every few seconds while a run is queued, so without
	// this the same fence would produce a line per poll.
	claimFenceLogInterval = 5 * time.Minute
	// claimFenceLogMapCap bounds the dedupe map; entries older than the repeat
	// interval are useless and are pruned instead of growing the map forever.
	claimFenceLogMapCap = 256
)

// logClaimFence looks up the run that fences this agent's oldest queued task
// and logs it once the task has waited past claimFenceLogAfter. A lookup error
// (including pgx.ErrNoRows, which means no fence — another claim may simply
// have won the row) is not worth surfacing: this is diagnostics for an
// already-inconclusive claim, never a decision input.
func (s *TaskService) logClaimFence(ctx context.Context, agentID, runtimeID pgtype.UUID) {
	fence, err := s.Queries.GetClaimFenceBlocker(ctx, agentID)
	if err != nil || !fence.QueuedCreatedAt.Valid {
		return
	}
	queuedFor := time.Since(fence.QueuedCreatedAt.Time)
	if queuedFor < claimFenceLogAfter {
		return
	}
	queuedTaskID := util.UUIDToString(fence.QueuedTaskID)
	if !s.shouldLogClaimFence(queuedTaskID, time.Now()) {
		return
	}
	slog.Info("queued run blocked by active run",
		"queued_task_id", queuedTaskID,
		"blocked_by_task_id", util.UUIDToString(fence.ActiveTaskID),
		"blocked_by_status", fence.ActiveStatus,
		"queued_for", queuedFor.Round(time.Second).String(),
		"agent_id", util.UUIDToString(agentID),
		"runtime_id", util.UUIDToString(runtimeID),
	)
}

// shouldLogClaimFence is the per-queued-task rate limiter behind
// claimFenceLogInterval. Zero-value safe: a TaskService built without
// NewTaskService still gets a usable map.
func (s *TaskService) shouldLogClaimFence(queuedTaskID string, now time.Time) bool {
	s.claimFenceMu.Lock()
	defer s.claimFenceMu.Unlock()
	if s.claimFenceLoggedAt == nil {
		s.claimFenceLoggedAt = make(map[string]time.Time, claimFenceLogMapCap)
	}
	if last, ok := s.claimFenceLoggedAt[queuedTaskID]; ok && now.Sub(last) < claimFenceLogInterval {
		return false
	}
	if len(s.claimFenceLoggedAt) >= claimFenceLogMapCap {
		for id, at := range s.claimFenceLoggedAt {
			if now.Sub(at) >= claimFenceLogInterval {
				delete(s.claimFenceLoggedAt, id)
			}
		}
	}
	s.claimFenceLoggedAt[queuedTaskID] = now
	return true
}
