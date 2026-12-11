package service

// M-695: honor a provider's stated reset time.
//
// A provider that refuses work usually says when it will accept it again —
// "You've hit your weekly limit · resets Dec 2, 5am (Asia/Ho_Chi_Minh)",
// "(monthly, resets in 3d 15h)". The fail path ignored that and always armed
// DefaultTierCooldown, so an exhausted tier became selectable again 15 minutes
// later while its real window still had days to run: every subsequent
// auto-resolved run picked the same dead member, failed the same way, and the
// card sat idle until a human woke it (M-175 runs 01a23211/01a2324e/01a232b5/
// 01a23303).
//
// This file reads the stated reset. task.go arms the cooldown with it
// (tierCooldownUntil) and tier_failover.go hands the work to the next tier in
// the meantime.

import (
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/multica-ai/multica/server/pkg/taskfailure"
)

// tierResetMaxHorizon bounds what a parsed reset may claim. A refusal naming a
// reset further out than this is a misparse or a plan change, and cooling a
// tier for a week on one bad string would take the workspace's capacity away
// silently. Past, unparsable, unknown-zone and beyond-horizon all fall back to
// DefaultTierCooldown.
const tierResetMaxHorizon = 8 * 24 * time.Hour

// tierResettingReasons are the failures whose text states a provider reset. A
// missing model is a property of the tier member, not a quota window, so it
// keeps the short default (M-634).
//
// M-729's usage-policy refusal is a member of the set for a different reason:
// failover must hand the work to the next tier, but the refusal names no
// reset, so tierCooldownUntil arms the long horizon below instead of parsing
// one from the text.
var tierResettingReasons = map[string]bool{
	taskfailure.ReasonAgentProviderQuotaLimit.String():          true,
	taskfailure.ReasonAgentProviderCapacityOrRateLimit.String(): true,
	taskfailure.ReasonPromptPolicyRefused.String():              true,
}

var (
	// "resets 5am (Asia/Ho_Chi_Minh)", "resets 2:10am (UTC)",
	// "resets Dec 2, 5am (Asia/Ho_Chi_Minh)". The date is optional; a time
	// without one means its next occurrence.
	tierResetClockPattern = regexp.MustCompile(`(?i)resets?\s+(?:([a-z]{3,9})\s+(\d{1,2}),?\s+)?(\d{1,2})(?::(\d{2}))?\s*(am|pm)\s*\(\s*([A-Za-z0-9_+/-]+)\s*\)`)

	// "resets in 3d 15h", "resets in 45m". A duration needs no zone.
	tierResetDurationPattern = regexp.MustCompile(`(?i)resets?\s+in\s+(?:(\d+)\s*d(?:ays?)?)?\s*(?:(\d+)\s*h(?:ours?)?)?\s*(?:(\d+)\s*m(?:in(?:ute)?s?)?)?`)
)

// promptPolicyRefusedCooldown arms a cooldown for a usage-policy refusal: the
// tier does not become usable again after 15 minutes, so the short default
// would re-offer the same Freebuff tier to the next trigger. M-838 caps it at
// one hour: the refusal is a member/route problem the failover path already
// works around, and a multi-day or week-long window silently removed a
// workspace's capacity (the 6-day freebuff-solar cooling was the report).
const promptPolicyRefusedCooldown = time.Hour

// tierCooldownUntil is the cooldown deadline to arm after reason's failure:
// the provider's stated reset when the message carries one, DefaultTierCooldown
// otherwise.
func tierCooldownUntil(reason, errMsg string, now time.Time) time.Time {
	if reason == taskfailure.ReasonPromptPolicyRefused.String() {
		return now.Add(promptPolicyRefusedCooldown)
	}
	if tierResettingReasons[reason] {
		if reset, ok := tierResetAt(errMsg, now); ok {
			return reset
		}
	}
	return now.Add(DefaultTierCooldown)
}

// tierResetAt parses the reset instant a provider refusal states in errMsg.
// ok is false for every message that does not name a usable future reset: no
// reset text, an unknown zone, a malformed clock, an instant already past, or
// one beyond tierResetMaxHorizon.
func tierResetAt(errMsg string, now time.Time) (time.Time, bool) {
	if at, ok := tierResetFromDuration(errMsg, now); ok {
		return at, true
	}
	match := tierResetClockPattern.FindStringSubmatch(errMsg)
	if match == nil {
		return time.Time{}, false
	}
	return tierResetFromClock(match, now)
}

// tierResetFromDuration handles the "resets in 3d 15h" form.
func tierResetFromDuration(errMsg string, now time.Time) (time.Time, bool) {
	match := tierResetDurationPattern.FindStringSubmatch(errMsg)
	if match == nil {
		return time.Time{}, false
	}
	if match[1] == "" && match[2] == "" && match[3] == "" {
		// "resets in" with no number says nothing usable.
		return time.Time{}, false
	}
	var total time.Duration
	for i, unit := range []time.Duration{24 * time.Hour, time.Hour, time.Minute} {
		if match[i+1] == "" {
			continue
		}
		n, err := strconv.Atoi(match[i+1])
		if err != nil || n < 0 {
			return time.Time{}, false
		}
		total += time.Duration(n) * unit
	}
	if total <= 0 || total > tierResetMaxHorizon {
		return time.Time{}, false
	}
	return now.Add(total), true
}

// tierResetFromClock handles the clock-with-zone forms. groups are the clock
// pattern's submatches: date name, day, hour, minute, am/pm, zone.
func tierResetFromClock(groups []string, now time.Time) (time.Time, bool) {
	dateName, dayText, hourText, minuteText, meridiem, zoneName := groups[1], groups[2], groups[3], groups[4], groups[5], groups[6]
	loc, ok := tierResetLocation(zoneName)
	if !ok {
		return time.Time{}, false
	}
	hour, err := strconv.Atoi(hourText)
	if err != nil || hour < 1 || hour > 12 {
		return time.Time{}, false
	}
	minute := 0
	if minuteText != "" {
		minute, err = strconv.Atoi(minuteText)
		if err != nil || minute > 59 {
			return time.Time{}, false
		}
	}
	switch strings.ToLower(meridiem) {
	case "am":
		if hour == 12 {
			hour = 0
		}
	case "pm":
		if hour != 12 {
			hour += 12
		}
	default:
		return time.Time{}, false
	}

	local := now.In(loc)
	var at time.Time
	if dayText != "" {
		month, ok := tierResetMonth(dateName)
		day, dayErr := strconv.Atoi(dayText)
		if !ok || dayErr != nil || day < 1 || day > 31 {
			return time.Time{}, false
		}
		at = time.Date(local.Year(), month, day, hour, minute, 0, 0, loc)
	} else {
		// No date: the next occurrence of that wall-clock time. A time already
		// passed today is tomorrow's.
		at = time.Date(local.Year(), local.Month(), local.Day(), hour, minute, 0, 0, loc)
		if !at.After(now) {
			at = at.Add(24 * time.Hour)
		}
	}
	if !at.After(now) {
		return time.Time{}, false
	}
	if at.Sub(now) > tierResetMaxHorizon {
		return time.Time{}, false
	}
	return at.UTC(), true
}

// tierResetLocation resolves the zone a reset names. An IANA name or UTC only:
// an unreadable or absent zone is not evidence of when the window ends, so the
// caller keeps the default cooldown rather than guessing an offset.
func tierResetLocation(name string) (*time.Location, bool) {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "utc", "gmt", "z":
		return time.UTC, true
	}
	loc, err := time.LoadLocation(name)
	if err != nil {
		return nil, false
	}
	return loc, true
}

// tierResetMonth maps a month name or abbreviation onto its month.
func tierResetMonth(name string) (time.Month, bool) {
	switch strings.ToLower(name)[:min(3, len(name))] {
	case "jan":
		return time.January, true
	case "feb":
		return time.February, true
	case "mar":
		return time.March, true
	case "apr":
		return time.April, true
	case "may":
		return time.May, true
	case "jun":
		return time.June, true
	case "jul":
		return time.July, true
	case "aug":
		return time.August, true
	case "sep":
		return time.September, true
	case "oct":
		return time.October, true
	case "nov":
		return time.November, true
	case "dec":
		return time.December, true
	}
	return 0, false
}
