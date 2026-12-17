package service

import (
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/taskfailure"
)

func TestProviderQuotaResumeAtParsesFiveHourReset(t *testing.T) {
	now := time.Date(2026, 12, 17, 0, 0, 0, 0, time.UTC)
	errMsg := "You've hit your 5-hour limit · resets 9:10am (Asia/Ho_Chi_Minh)"
	at, blocked := providerQuotaBlockedUntil(taskfailure.ReasonAgentProviderQuotaLimit.String(), errMsg, now, now)
	if !blocked {
		t.Fatalf("expected quota wall for %q", errMsg)
	}
	want := time.Date(2026, 12, 17, 2, 10, 0, 0, time.UTC) // 09:10 +07
	if !at.Equal(want) {
		t.Fatalf("resume at = %s, want %s", at, want)
	}
}

func TestProviderQuotaResumeAtFallsBackToSixtyMinutes(t *testing.T) {
	now := time.Date(2026, 12, 17, 0, 0, 0, 0, time.UTC)
	for _, errMsg := range []string{
		"You've hit your 5-hour limit",
		"Claude API 402 insufficient_balance",
		"no parsable reset here",
	} {
		at, ok := providerQuotaResumeAt(taskfailure.ReasonAgentProviderQuotaLimit.String(), errMsg, now)
		if !ok || !at.Equal(now.Add(60*time.Minute)) {
			t.Fatalf("%q: resume = %s ok=%v, want now+60m", errMsg, at, ok)
		}
	}
}

func TestProviderQuotaResumeAtIgnoresNonQuotaAndPastResets(t *testing.T) {
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	if _, blocked := providerQuotaBlockedUntil("agent_error.process_failure", "exit status 1", now, now); blocked {
		t.Fatal("process failure must not be treated as a quota wall")
	}
	// A stated reset beyond the parser's horizon is ignored and the
	// conservative 60-minute fallback is used instead.
	tooFar := "You've hit your 5-hour limit · resets in 300d"
	at, blocked := providerQuotaBlockedUntil(taskfailure.ReasonAgentProviderQuotaLimit.String(), tooFar, now, now)
	if !blocked || !at.Equal(now.Add(60*time.Minute)) {
		t.Fatalf("beyond-horizon reset = %s blocked=%v, want now+60m", at, blocked)
	}
}

func TestProviderQuotaResumeAtClassifiesLegacyUnknownReasonFromText(t *testing.T) {
	now := time.Date(2026, 12, 17, 0, 0, 0, 0, time.UTC)
	errMsg := "You've hit your 5-hour limit · resets 9:10am (Asia/Ho_Chi_Minh)"
	at, blocked := providerQuotaBlockedUntil(taskfailure.ReasonAgentUnknown.String(), errMsg, now, now)
	if !blocked || !at.Equal(time.Date(2026, 12, 17, 2, 10, 0, 0, time.UTC)) {
		t.Fatalf("legacy unknown quota row not detected: at=%s blocked=%v", at, blocked)
	}
}

func TestDelegatedFailureRecoveryQuotaWording(t *testing.T) {
	failedID := util.MustParseUUID("01a28181-05c4-7986-a79c-4e8d1960cf05")
	failed := db.AgentTaskQueue{
		ID:            failedID,
		FailureReason: pgtype.Text{String: taskfailure.ReasonAgentProviderQuotaLimit.String(), Valid: true},
		Error:         pgtype.Text{String: "You've hit your 5-hour limit · resets 9:10am (Asia/Ho_Chi_Minh)", Valid: true},
	}
	prompt := DelegatedFailureRecoveryPromptContent(failed, db.AgentTaskQueue{})
	if !strings.Contains(prompt, "hit a provider quota limit; resumes at ") {
		t.Fatalf("quota prompt missing resume wording:\n%s", prompt)
	}
	note := delegatedFailureQuotaResumeNote(db.AgentTaskQueue{
		FailureReason: pgtype.Text{String: taskfailure.ReasonAgentProcessFailure.String(), Valid: true},
		Error:         pgtype.Text{String: "exit status 1", Valid: true},
	}, time.Now())
	if note != "" {
		t.Fatalf("non-quota failure got quota note %q", note)
	}
}

// Regression (PR 588 review defect 1): the wall is anchored to when the run
// failed, not to read time. After the stated reset passes, an old failure must
// stop deferring wakeups/recovery; the fallback must also expire.
func TestProviderQuotaWallUsesFailureTimeNotReadTime(t *testing.T) {
	reason := taskfailure.ReasonAgentProviderQuotaLimit.String()
	errMsg := "You've hit your 5-hour limit · resets 9:10am (Asia/Ho_Chi_Minh)"
	// Failed 2026-12-16 00:00Z; its 09:10 +07 reset was 2026-12-16 02:10Z.
	failedAt := time.Date(2026, 12, 16, 0, 0, 0, 0, time.UTC)
	readTime := time.Date(2026, 12, 17, 0, 0, 0, 0, time.UTC)
	if at, blocked := providerQuotaBlockedUntil(reason, errMsg, failedAt, readTime); blocked {
		t.Fatalf("old failure still blocked after reset: at=%s", at)
	}
	// Same day: still inside the wall until 02:10Z.
	if at, blocked := providerQuotaBlockedUntil(reason, errMsg, failedAt, failedAt.Add(time.Hour)); !blocked || !at.Equal(time.Date(2026, 12, 16, 2, 10, 0, 0, time.UTC)) {
		t.Fatalf("fresh failure should block until 02:10Z: at=%s blocked=%v", at, blocked)
	}
	// Fallback: unparseable quota failure 30 minutes old leaves 30 minutes.
	fallbackAt, blocked := providerQuotaBlockedUntil(reason, "quota exceeded", readTime.Add(-30*time.Minute), readTime)
	if !blocked || !fallbackAt.Equal(readTime.Add(30*time.Minute)) {
		t.Fatalf("fallback should expire 60m after failure: at=%s blocked=%v", fallbackAt, blocked)
	}
	if _, blocked := providerQuotaBlockedUntil(reason, "quota exceeded", readTime.Add(-2*time.Hour), readTime); blocked {
		t.Fatal("fallback still blocked two hours after failure")
	}
}
