package service

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"testing"
)

// TestClaimFenceLogNamesBlockingRun is the M-769 regression guard for the
// daemon-side half of the card: a claim that saw a queued run and still got
// nothing back must name the run that is holding the per-(issue, agent) fence,
// after the queued run has waited a while, and must not repeat itself on every
// poll. Before this the only evidence was a counter
// (no_tasks/candidates_unclaimed) that said "something blocked it", never what.
func TestClaimFenceLogNamesBlockingRun(t *testing.T) {
	f := newClaimDecisionFixture(t, 5)
	blockerID := f.insertTask(t, "running")
	queuedID := f.insertTask(t, "queued")
	ctx := context.Background()

	// The queued run must have been waiting past claimFenceLogAfter before the
	// line is worth printing; a race against a just-started run is normal.
	if _, err := f.pool.Exec(ctx, `UPDATE agent_task_queue SET created_at = now() - interval '2 minutes' WHERE id = $1`, queuedID); err != nil {
		t.Fatalf("age queued task: %v", err)
	}

	var logs bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(previous) })

	f.svc.logClaimFence(ctx, f.agentID, f.runtimeID)
	out := logs.String()
	for _, want := range []string{"queued run blocked by active run", queuedID, blockerID, "running"} {
		if !strings.Contains(out, want) {
			t.Fatalf("claim fence log is missing %q: %s", want, out)
		}
	}

	// Same fence, next poll: already reported, so nothing new is printed.
	logs.Reset()
	f.svc.logClaimFence(ctx, f.agentID, f.runtimeID)
	if got := logs.String(); got != "" {
		t.Fatalf("fenced run was reported twice inside the interval: %s", got)
	}

	// Once the blocker is terminal the fence is gone and there is nothing to
	// report even for a fresh queued task.
	if _, err := f.pool.Exec(ctx, `UPDATE agent_task_queue SET status = 'completed', completed_at = now() WHERE id = $1`, blockerID); err != nil {
		t.Fatalf("complete blocker: %v", err)
	}
	f.svc.claimFenceLoggedAt = nil
	logs.Reset()
	f.svc.logClaimFence(ctx, f.agentID, f.runtimeID)
	if got := logs.String(); got != "" {
		t.Fatalf("reported a fence after the blocking run completed: %s", got)
	}
}

// TestClaimFenceLogIgnoresFreshQueue pins the age gate: a second run queued
// moments ago is racing a legitimately working first run, and logging it would
// turn every normal sequential run into a warning.
func TestClaimFenceLogIgnoresFreshQueue(t *testing.T) {
	f := newClaimDecisionFixture(t, 5)
	f.insertTask(t, "running")
	f.insertTask(t, "queued")

	var logs bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(previous) })

	f.svc.logClaimFence(context.Background(), f.agentID, f.runtimeID)
	if got := logs.String(); got != "" {
		t.Fatalf("a freshly queued run was reported as fenced: %s", got)
	}
}
