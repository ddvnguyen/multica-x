package service

import (
	"testing"
	"time"

	"github.com/multica-ai/multica/server/internal/util"
	"github.com/multica-ai/multica/server/pkg/taskfailure"
)

// TestTierFailover_PolicyRefusedOnTierZeroRunsOnTierOne is the M-729 routing
// acceptance case, extended by M-918: a usage-policy refusal on the idx-0 tier
// is the provider refusing the turn, not the tier, so the work is retried on a
// fresh thread up to the three-attempt budget first. Only when that budget is
// spent does the member cool and the work move to the next tier — never by
// resuming the refused Freebuff thread.
func TestTierFailover_PolicyRefusedOnTierZeroRunsOnTierOne(t *testing.T) {
	f := newTierFailoverFixture(t)
	ctx := t.Context()

	first, err := f.svc.EnqueueTaskForIssue(ctx, f.issue)
	if err != nil {
		t.Fatalf("enqueue: %v", err)
	}
	f.runTask(t, first.ID)
	f.failTask(t, first.ID, tierFailoverRefusalMsg, taskfailure.ReasonPromptPolicyRefused.String())

	// Attempt 2 of 3: the same tier again, never a failover yet.
	queued := f.queuedTasks(t)
	if len(queued) != 1 {
		t.Fatalf("runnable runs after the first refusal = %d, want exactly 1 retry", len(queued))
	}
	second := queued[0]
	if got := util.UUIDToString(second.TierID); got != f.tierA {
		t.Fatalf("retry tier = %s, want the refused tier %s retried in place", got, f.tierA)
	}
	if second.Attempt != first.Attempt+1 {
		t.Fatalf("retry attempt = %d, want %d", second.Attempt, first.Attempt+1)
	}
	if second.MaxAttempts < promptPolicyRefusedMaxAttempts {
		t.Fatalf("retry max attempts = %d, want the M-918 budget %d", second.MaxAttempts, promptPolicyRefusedMaxAttempts)
	}

	// Attempt 3 of 3: still on tier A.
	f.runTask(t, second.ID)
	f.failTask(t, second.ID, tierFailoverRefusalMsg, taskfailure.ReasonPromptPolicyRefused.String())
	queued = f.queuedTasks(t)
	if len(queued) != 1 {
		t.Fatalf("runnable runs after the second refusal = %d, want exactly 1 retry", len(queued))
	}
	third := queued[0]
	if got := util.UUIDToString(third.TierID); got != f.tierA {
		t.Fatalf("last attempt tier = %s, want the refused tier %s", got, f.tierA)
	}

	// The budget is spent: the member cools and the work moves to tier B.
	f.runTask(t, third.ID)
	f.failTask(t, third.ID, tierFailoverRefusalMsg, taskfailure.ReasonPromptPolicyRefused.String())
	queued = f.queuedTasks(t)
	if len(queued) != 1 {
		t.Fatalf("runnable runs after failover = %d, want exactly 1", len(queued))
	}
	replacement := queued[0]
	if got := util.UUIDToString(replacement.TierID); got != f.tierB {
		t.Fatalf("replacement tier = %s, want the next tier %s", got, f.tierB)
	}
	if got := util.UUIDToString(replacement.RuntimeID); got != f.rtB {
		t.Fatalf("replacement runtime = %s, want tier B's runtime %s", got, f.rtB)
	}
}

const tierFailoverRefusalMsg = "⚠️ Freebuff did not send this message to the model. " +
	"It breaks the usage policy (Driven by another agent): it reads as a job handed over by another agent."

// TestTierFailover_PolicyRefusalCooldownIsCapped pins the M-838 cooldown: a
// usage-policy refusal is not a window that resets, so the member must cool
// beyond the 15-minute short default, but no longer than one hour. The old
// multi-day window (7 days, capped at the 8-day horizon) took a workspace's
// capacity away for the rest of the week on a single refusal; failover already
// moves the work to another tier, so an hour is the right retry horizon.
//
// M-918 defers the arm until the three-attempt budget is spent: cooling on the
// first refusal would retire a tier that is about to be retried. The window is
// unchanged once it is armed.
func TestTierFailover_PolicyRefusalCooldownIsCapped(t *testing.T) {
	f := newTierFailoverFixture(t)
	ctx := t.Context()

	first, err := f.svc.EnqueueTaskForIssue(ctx, f.issue)
	if err != nil {
		t.Fatalf("enqueue: %v", err)
	}
	f.runTask(t, first.ID)
	f.failTask(t, first.ID, tierFailoverRefusalMsg, taskfailure.ReasonPromptPolicyRefused.String())

	if until := f.tierCooldownUntil(t, f.tierA); until.Valid {
		t.Fatalf("tier A cooled at %s while a retry is still pending, want no cooldown yet", until.Time)
	}

	for attempt := 2; attempt <= promptPolicyRefusedMaxAttempts; attempt++ {
		queued := f.queuedTasks(t)
		if len(queued) != 1 {
			t.Fatalf("attempt %d: runnable runs = %d, want exactly 1", attempt, len(queued))
		}
		f.runTask(t, queued[0].ID)
		f.failTask(t, queued[0].ID, tierFailoverRefusalMsg, taskfailure.ReasonPromptPolicyRefused.String())
	}

	until := f.tierCooldownUntil(t, f.tierA)
	if !until.Valid {
		t.Fatal("tier A cooldown was not armed")
	}
	window := time.Until(until.Time)
	if window > promptPolicyRefusedCooldown+time.Minute {
		t.Fatalf("tier A cooldown window = %s, want at most the M-838 %s cap", window, promptPolicyRefusedCooldown)
	}
	// Allow for the time elapsed inside the fail path.
	if window < promptPolicyRefusedCooldown-5*time.Minute {
		t.Fatalf("tier A cooldown window = %s, want the full M-838 %s horizon", window, promptPolicyRefusedCooldown)
	}
}

// TestTierCooldownUntil_PolicyRefusalIgnoresResetText pins that the capped
// horizon applies even when the message happens to carry quota-style reset
// wording: the refusal names no reset, and parsing one from it would cool the
// tier on a fiction.
func TestTierCooldownUntil_PolicyRefusalIgnoresResetText(t *testing.T) {
	now := time.Now()
	got := tierCooldownUntil(taskfailure.ReasonPromptPolicyRefused.String(),
		"limit hit, resets in 5m (UTC)", now)
	if want := now.Add(promptPolicyRefusedCooldown); got.Sub(want) > time.Minute {
		t.Fatalf("cooldown = %s, want the %s horizon from now", got.Sub(now), promptPolicyRefusedCooldown)
	}
}
