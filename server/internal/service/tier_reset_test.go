package service

// M-695: the provider-reset parser behind the tier cooldown. Every row of the
// decision the Architect approved is here: the four clock forms, the duration
// form, and each fallback back to DefaultTierCooldown.

import (
	"testing"
	"time"

	"github.com/multica-ai/multica/server/pkg/taskfailure"
)

func TestTierResetAt(t *testing.T) {
	// 2026-12-01T16:00Z is 2026-12-01 23:00 in Asia/Ho_Chi_Minh (+07).
	now := time.Date(2026, 12, 1, 16, 0, 0, 0, time.UTC)
	hanoi := func(y int, mo time.Month, d, h, mi int) time.Time {
		return time.Date(y, mo, d, h, mi, 0, 0, time.FixedZone("ICT", 7*60*60)).UTC()
	}

	cases := []struct {
		name string
		msg  string
		want time.Time
		ok   bool
	}{
		{
			// The form M-175's Role runs actually carried.
			name: "weekly limit with a dated clock",
			msg:  "You've hit your weekly limit · resets Dec 2, 5am (Asia/Ho_Chi_Minh)",
			want: hanoi(2026, 12, 2, 5, 0),
			ok:   true,
		},
		{
			name: "clock with minutes, next occurrence",
			msg:  "You've hit your 5-hour limit · resets 2:10am (Asia/Ho_Chi_Minh)",
			want: hanoi(2026, 12, 2, 2, 10),
			ok:   true,
		},
		{
			name: "clock without minutes, next occurrence",
			msg:  "You've hit your weekly limit · resets 5am (Asia/Ho_Chi_Minh)",
			want: hanoi(2026, 12, 2, 5, 0),
			ok:   true,
		},
		{
			name: "pm clock in UTC rolls to tomorrow when already past",
			msg:  "rate limited · resets 2pm (UTC)",
			want: time.Date(2026, 12, 2, 14, 0, 0, 0, time.UTC),
			ok:   true,
		},
		{
			name: "noon and midnight edges",
			msg:  "resets 12am (UTC)",
			want: time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC),
			ok:   true,
		},
		{
			name: "duration form, days and hours",
			msg:  "429 OpenCode Go usage limit reached (monthly, resets in 3d 15h)",
			want: now.Add(3*24*time.Hour + 15*time.Hour),
			ok:   true,
		},
		{
			name: "duration form, minutes",
			msg:  "resets in 45m",
			want: now.Add(45 * time.Minute),
			ok:   true,
		},
		{
			// M-1183: Freebuff's daily-hours quota refusal states its return
			// with "come back in" instead of "resets in".
			name: "freebuff hours come back in minutes",
			msg:  "⚠️ An hour of DeepSeek V4.1 Flash uses 2 hours and you have 0 hours. Today's hours come back in 47 minutes. Turn on auto top-up to keep going: https://freebuff.com/freebucks. Upgrade to Plus for 40 hours a day. https://freebuff.com/plans (provider returned error)",
			want: now.Add(47 * time.Minute),
			ok:   true,
		},
		{
			name: "freebuff hours come back in hours and minutes",
			msg:  "Today's hours come back in 5h 8m",
			want: now.Add(5*time.Hour + 8*time.Minute),
			ok:   true,
		},
		{
			name: "freebuff hours come back in hours",
			msg:  "Today's hours come back in 2 hours",
			want: now.Add(2 * time.Hour),
			ok:   true,
		},
		{
			// The shape a Codebuddy quota 429 carries (M-887): an ISO wall
			// clock with an explicit UTC offset. 21:23:19 at UTC+8 is
			// 13:23:19 UTC.
			name: "codebuddy ISO reset with a positive offset",
			msg:  "429 Too Many Requests: rate limit reached, reset at 2026-12-02 21:23:19 UTC+8",
			want: time.Date(2026, 12, 2, 13, 23, 19, 0, time.UTC),
			ok:   true,
		},
		{
			name: "ISO reset without seconds",
			msg:  "usage limit exceeded, reset at 2026-12-02 09:05 UTC-05",
			want: time.Date(2026, 12, 2, 14, 5, 0, 0, time.UTC),
			ok:   true,
		},
		{
			name: "ISO reset with a colon offset",
			msg:  "reset at 2026-12-02 20:00:00 UTC+08:00",
			want: time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC),
			ok:   true,
		},
		{
			// A bare local timestamp would be a guess of up to a day in the
			// wrong direction, so it keeps the default cooldown.
			name: "ISO reset without an offset",
			msg:  "reset at 2026-12-02 21:23:19",
			ok:   false,
		},
		{
			name: "ISO reset with an impossible date",
			msg:  "reset at 2026-02-30 21:23:19 UTC+8",
			ok:   false,
		},
		{
			name: "ISO reset already past",
			msg:  "reset at 2026-11-30 21:23:19 UTC+8",
			ok:   false,
		},

		// Fallbacks: each keeps DefaultTierCooldown.
		{
			name: "no reset text at all",
			msg:  "opencode model selection failed: model not found",
			ok:   false,
		},
		{
			name: "unknown zone",
			msg:  "resets 5am (Mars/Olympus)",
			ok:   false,
		},
		{
			name: "dated clock already past",
			msg:  "resets Dec 2, 5am (Asia/Ho_Chi_Minh)",
			ok:   false,
		},
		{
			name: "dated clock beyond the horizon",
			msg:  "resets Dec 20, 5am (UTC)",
			ok:   false,
		},
		{
			name: "duration beyond the horizon",
			msg:  "resets in 20d",
			ok:   false,
		},
		{
			name: "clock without a zone",
			msg:  "resets 5am",
			ok:   false,
		},
		{
			name: "impossible hour",
			msg:  "resets 13am (UTC)",
			ok:   false,
		},
		{
			name: "no number after resets in",
			msg:  "resets in",
			ok:   false,
		},
		{
			name: "prose that is not a reset",
			msg:  "resets soon",
			ok:   false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// The "dated clock already past" row needs a now after the date.
			reference := now
			if tc.name == "dated clock already past" {
				reference = time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
			}
			got, ok := tierResetAt(tc.msg, reference)
			if ok != tc.ok {
				t.Fatalf("ok = %v, want %v (got %s)", ok, tc.ok, got)
			}
			if !ok {
				return
			}
			if !got.Equal(tc.want) {
				t.Fatalf("reset = %s, want %s", got.UTC(), tc.want.UTC())
			}
		})
	}
}

// TestTierResetFromRetryAfter pins M-908: an ACP provider refusal states its
// own back-off in the error payload, and that window — not the 15-minute
// default — is what the member cools for.
func TestTierResetFromRetryAfter(t *testing.T) {
	now := time.Date(2026, 12, 1, 16, 0, 0, 0, time.UTC)
	// The captured live message (Engineer run 2026-12-13, provider.quota 429).
	quota := `session/prompt: Internal error: Free usage limit reached for ` +
		`opencode/deepseek-v4.1-flash-free (code=-32603, data={"service":"session",` +
		`"errorName":"provider.quota","status":429,"retryAfterMs":82940000})`

	cases := []struct {
		name string
		msg  string
		want time.Duration
		ok   bool
	}{
		{
			name: "the real provider.quota message",
			msg:  quota,
			want: 82940 * time.Second,
			ok:   true,
		},
		{
			name: "flattened key=value form",
			msg:  "provider.quota retryAfterMs=600000",
			want: 10 * time.Minute,
			ok:   true,
		},
		{
			name: "sub-minute window is floored",
			msg:  `data={"retryAfterMs":1500}`,
			want: tierResetRetryAfterFloor,
			ok:   true,
		},
		{
			name: "beyond-a-day window is capped",
			msg:  `data={"retryAfterMs":604800000}`,
			want: tierResetRetryAfterCap,
			ok:   true,
		},
		{
			name: "zero means no stated window",
			msg:  `data={"retryAfterMs":0}`,
			ok:   false,
		},
		{
			name: "absent field",
			msg:  "provider.quota: free usage limit reached",
			ok:   false,
		},
		{
			name: "a header like Retry-After is not this field",
			msg:  "Retry-After: 120",
			ok:   false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := tierResetFromRetryAfter(tc.msg, now)
			if ok != tc.ok {
				t.Fatalf("ok = %v, want %v (got %s)", ok, tc.ok, got)
			}
			if !ok {
				return
			}
			if want := now.Add(tc.want); !got.Equal(want) {
				t.Fatalf("reset = %s, want %s", got.UTC(), want.UTC())
			}
		})
	}
}

// TestTierCooldownUntilRetryAfter pins the end-to-end path: a 429 the
// classifier already labels provider_quota_limit cools the member for the
// stated retryAfterMs instead of DefaultTierCooldown. M-908 exists because the
// quota reason was already in tierCooldownReasons but the window was ignored.
func TestTierCooldownUntilRetryAfter(t *testing.T) {
	now := time.Date(2026, 12, 1, 16, 0, 0, 0, time.UTC)
	msg := `session/prompt: Internal error: Free usage limit reached (code=-32603, ` +
		`data={"service":"session","errorName":"provider.quota","status":429,"retryAfterMs":82940000})`

	if reason := taskfailure.Classify(msg); reason != taskfailure.ReasonAgentProviderQuotaLimit {
		t.Fatalf("classified as %s, want provider_quota_limit", reason)
	}
	want := now.Add(82940 * time.Second)
	if got := tierCooldownUntil(taskfailure.ReasonAgentProviderQuotaLimit.String(), msg, now); !got.Equal(want) {
		t.Fatalf("cooldown = %s, want %s", got.UTC(), want.UTC())
	}
}

// M-1183: the end-to-end path for Freebuff's daily-hours refusal: it must be
// classified as a provider quota wall (not provider_server_error from its
// "(provider returned error)" wrapper), and the member must cool until the
// stated "hours come back in" instant.
func TestTierCooldownUntilFreebuffZeroHours(t *testing.T) {
	now := time.Date(2026, 12, 25, 16, 33, 15, 0, time.UTC)
	msg := "freebuff turn ended with outcome error: ⚠️ An hour of DeepSeek V4.1 Flash uses 2 hours and you have 0 hours. Today's hours come back in 5h 8m. Turn on auto top-up to keep going: https://freebuff.com/freebucks. Upgrade to Plus for 40 hours a day. https://freebuff.com/plans (provider returned error); codebuddy stderr: freebuff rejected the prompt, resend 1/5 in 11813ms: freebuff turn ended with outcome error: ⚠️ An hour of DeepSeek V4.1 Flash uses 2 hours and you have 0 hours. Today's hours come back in 5h 10m."
	reason := taskfailure.Classify(msg)
	if reason != taskfailure.ReasonAgentProviderQuotaLimit {
		t.Fatalf("classified as %s, want provider_quota_limit", reason)
	}
	want := now.Add(5*time.Hour + 8*time.Minute)
	if got := tierCooldownUntil(reason.String(), msg, now); !got.Equal(want) {
		t.Fatalf("cooldown = %s, want %s", got.UTC(), want.UTC())
	}
}

// TestTierResetAtHorizonBoundary pins the 8-day rule from both sides: exactly
// at the horizon is honored, a minute past it falls back.
func TestTierResetAtHorizonBoundary(t *testing.T) {
	now := time.Date(2026, 12, 1, 16, 0, 0, 0, time.UTC)
	if got, ok := tierResetAt("resets in 8d", now); !ok || !got.Equal(now.Add(tierResetMaxHorizon)) {
		t.Fatalf("8d = %s, %v; want the horizon honored", got, ok)
	}
	if _, ok := tierResetAt("resets in 8d 1m", now); ok {
		t.Fatal("8d 1m must fall back to the default cooldown")
	}
}

// TestTierCooldownUntil pins which reasons honor a stated reset and which keep
// the blind default.
func TestTierCooldownUntil(t *testing.T) {
	now := time.Date(2026, 12, 1, 16, 0, 0, 0, time.UTC)
	msg := "You've hit your weekly limit · resets Dec 2, 5am (Asia/Ho_Chi_Minh)"
	want := time.Date(2026, 12, 1, 22, 0, 0, 0, time.UTC) // 05:00 +07 on Dec 2

	for _, reason := range []string{
		taskfailure.ReasonAgentProviderQuotaLimit.String(),
		taskfailure.ReasonAgentProviderCapacityOrRateLimit.String(),
	} {
		if got := tierCooldownUntil(reason, msg, now); !got.Equal(want) {
			t.Errorf("%s: cooldown = %s, want the stated reset %s", reason, got, want)
		}
	}

	// A missing model is a property of the member, not a quota window: it keeps
	// the short default even when the text happens to name a reset.
	got := tierCooldownUntil(taskfailure.ReasonAgentModelNotFoundOrUnavailable.String(), msg, now)
	if !got.Equal(now.Add(DefaultTierCooldown)) {
		t.Fatalf("model_not_found cooldown = %s, want default %s", got, now.Add(DefaultTierCooldown))
	}

	// Unparsable text on a resetting reason keeps the default too.
	got = tierCooldownUntil(taskfailure.ReasonAgentProviderQuotaLimit.String(), "quota exceeded", now)
	if !got.Equal(now.Add(DefaultTierCooldown)) {
		t.Fatalf("unparsable cooldown = %s, want default %s", got, now.Add(DefaultTierCooldown))
	}

	// M-887: the Codebuddy form names an ISO instant with a UTC offset, and
	// the cooldown must land on that instant rather than the blind default.
	iso := "429 Too Many Requests: rate limit reached, reset at 2026-12-02 06:00:00 UTC+8"
	if got := tierCooldownUntil(taskfailure.ReasonAgentProviderCapacityOrRateLimit.String(), iso, now); !got.Equal(want) {
		t.Fatalf("ISO cooldown = %s, want %s", got.UTC(), want.UTC())
	}
}
