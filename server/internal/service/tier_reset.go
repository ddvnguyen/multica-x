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
	"os"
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

// tierRuntimeDownReasons are failures where the runtime/provider is down rather
// than refusing work: a runtime that went offline, one recovering, or a task
// that sat queued until it expired. They fail over to another tier like the
// provider refusals, but they never arm the long reset horizon — the failed
// member is cooled only for the short DefaultTierCooldown. They are kept out
// of tierResettingReasons so tierCooldownUntil cannot mistake them for a
// stated reset.
var tierRuntimeDownReasons = map[string]bool{
	taskfailure.ReasonRuntimeOffline.String():  true,
	taskfailure.ReasonRuntimeRecovery.String(): true,
	taskfailure.ReasonQueuedExpired.String():   true,
	// M-1100: a turn interrupted by a DSH process exit is a runtime-side
	// death, not a property of the work — fail over to the next healthy
	// tier. Scoped to the explicit turn_interrupted reason: generic
	// process_failure (any provider's exit status / panic) stays out, so
	// mid-turn provider crashes do not blindly fail over.
	taskfailure.ReasonAgentTurnInterrupted.String(): true,
}

var (
	// "resets 5am (Asia/Ho_Chi_Minh)", "resets 2:10am (UTC)",
	// "resets Dec 2, 5am (Asia/Ho_Chi_Minh)". The date is optional; a time
	// without one means its next occurrence.
	tierResetClockPattern = regexp.MustCompile(`(?i)resets?\s+(?:([a-z]{3,9})\s+(\d{1,2}),?\s+)?(\d{1,2})(?::(\d{2}))?\s*(am|pm)\s*\(\s*([A-Za-z0-9_+/-]+)\s*\)`)

	// "resets in 3d 15h", "resets in 45m", "Today's hours come back in 5h 8m".
	// A duration needs no zone.
	tierResetDurationPattern = regexp.MustCompile(`(?i)(?:resets?\s+in|come\s+back\s+in)\s+(?:(\d+)\s*d(?:ays?)?)?\s*(?:(\d+)\s*h(?:ours?)?)?\s*(?:(\d+)\s*m(?:in(?:ute)?s?)?)?`)

	// "reset at 2026-12-12 21:23:19 UTC+8" — the shape a Codebuddy quota 429
	// carries (M-887). The offset is required: a bare local timestamp would be
	// a guess of up to a day in the wrong direction, so it keeps the default.
	tierResetISOPattern = regexp.MustCompile(`(?i)resets?\s+at\s+(\d{4})-(\d{2})-(\d{2})[ T](\d{2}):(\d{2})(?::(\d{2}))?\s*(?:utc|gmt)?\s*([+-]\d{1,2}(?::?\d{2})?)`)

	// M-908: the machine-readable back-off an OpenCode ACP provider refusal
	// carries in its error payload — `data={"service":"session",
	// "errorName":"provider.quota","status":429,"retryAfterMs":82940000}`.
	// Both the JSON spelling (`"retryAfterMs":N`) and the flattened
	// `retryAfterMs=N` appear in captured messages, so the separator is optional
	// and either form matches.
	tierResetRetryAfterPattern = regexp.MustCompile(`(?i)retryafterms"?\s*[:=]\s*"?(\d+)`)
)

// M-908: a provider-stated retryAfterMs is a precise window, but not one this
// layer should trust without a bound — a parse of a plan change or a unit bug
// must not remove a member for a week. A window under a minute rounds up so the
// member is not re-picked inside the same failure burst. Within the bounds the
// value is used as stated (the 23h free-tier quota really is 23h).
const (
	tierResetRetryAfterCap   = 24 * time.Hour
	tierResetRetryAfterFloor = time.Minute
)

// promptPolicyRefusedCooldown arms a cooldown for a usage-policy refusal: the
// tier does not become usable again after 15 minutes, so the short default
// would re-offer the same Freebuff tier to the next trigger. M-838 caps it at
// one hour: the refusal is a member/route problem the failover path already
// works around, and a multi-day or week-long window silently removed a
// workspace's capacity (the 6-day freebuff-solar cooling was the report).
const promptPolicyRefusedCooldown = time.Hour

// M-887: a silent stop is a different failure from a stated provider reset.
// The daemon's watchdog kills a run whose backend produced no message, no tool
// call and no output for the first-output window — the shape an upstream 429
// takes over the OpenCode ACP transport, where the retry never surfaces.
//
// The base window is 30 minutes and doubles on each consecutive strike up to
// tierIdleWatchdogMaxCooldown (6h), so a burst of triggers on a dead member
// cannot keep re-running it, while a single transient silence does not take
// the tier away for the rest of the day. A completed run on the member resets
// the streak. MULTICA_TIER_IDLE_WATCHDOG_COOLDOWN overrides the base.
const DefaultTierIdleWatchdogCooldown = 30 * time.Minute

// tierIdleWatchdogMaxCooldown is the ceiling the doubling window may reach.
const tierIdleWatchdogMaxCooldown = 6 * time.Hour

// tierIdleWatchdogCooldownBase is the first-strike window. Read once at
// startup: it is an operational tuning knob, not a per-request decision.
var tierIdleWatchdogCooldownBase = tierIdleWatchdogBaseFromEnv()

func tierIdleWatchdogBaseFromEnv() time.Duration {
	raw := strings.TrimSpace(os.Getenv("MULTICA_TIER_IDLE_WATCHDOG_COOLDOWN"))
	if raw == "" {
		return DefaultTierIdleWatchdogCooldown
	}
	d, err := time.ParseDuration(raw)
	if err != nil || d <= 0 {
		return DefaultTierIdleWatchdogCooldown
	}
	return d
}

// tierIdleWatchdogCooldown sizes the window for strikes consecutive silent
// stops on one member (1 = the first). Doubling stops at the ceiling.
func tierIdleWatchdogCooldown(strikes int32) time.Duration {
	if strikes < 1 {
		strikes = 1
	}
	base := tierIdleWatchdogCooldownBase
	if base <= 0 {
		base = DefaultTierIdleWatchdogCooldown
	}
	d := base
	for i := int32(1); i < strikes && d < tierIdleWatchdogMaxCooldown; i++ {
		d *= 2
	}
	if d > tierIdleWatchdogMaxCooldown {
		d = tierIdleWatchdogMaxCooldown
	}
	return d
}

// M-914: consecutive-strike backoff for a quota/rate-limit refusal whose
// message names no parsable reset. The first unparsed strike cools the member
// for the short default (15m); each repeat escalates the window (15m → 30m →
// 1h → 2h → 6h), so a dead member is re-offered less and less often instead
// of every 15 minutes forever. A completed run on the member (or a refusal
// that does name a precise reset) resets the streak; see
// ResetModelTierMemberQuotaStrikes.
var tierQuotaStrikeBackoff = []time.Duration{
	15 * time.Minute,
	30 * time.Minute,
	time.Hour,
	2 * time.Hour,
	6 * time.Hour,
}

// tierModelNotFoundStrikeCooldown sizes the window for strikes consecutive
// model_not_found refusals on one member (1 = the first): 15m → 1h → 6h → 24h.
func tierModelNotFoundStrikeCooldown(strikes int32) time.Duration {
	if strikes < 1 {
		strikes = 1
	}
	switch strikes {
	case 1:
		return 15 * time.Minute
	case 2:
		return time.Hour
	case 3:
		return 6 * time.Hour
	default:
		return 24 * time.Hour
	}
}

// tierQuotaStrikeCooldown sizes the window for strikes consecutive unparsed
// quota/rate-limit refusals on one member (1 = the first).
func tierQuotaStrikeCooldown(strikes int32) time.Duration {
	if strikes < 1 {
		strikes = 1
	}
	idx := int(strikes) - 1
	if idx >= len(tierQuotaStrikeBackoff) {
		idx = len(tierQuotaStrikeBackoff) - 1
	}
	return tierQuotaStrikeBackoff[idx]
}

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
//
// A machine-readable retryAfterMs wins over any prose: it is the provider's own
// back-off, while "resets in 3h" is a rounded human restatement of it.
func tierResetAt(errMsg string, now time.Time) (time.Time, bool) {
	if at, ok := tierResetFromRetryAfter(errMsg, now); ok {
		return at, true
	}
	if at, ok := tierResetFromDuration(errMsg, now); ok {
		return at, true
	}
	if at, ok := tierResetFromISO(errMsg, now); ok {
		return at, true
	}
	match := tierResetClockPattern.FindStringSubmatch(errMsg)
	if match == nil {
		return time.Time{}, false
	}
	return tierResetFromClock(match, now)
}

// tierResetFromRetryAfter handles the ACP `retryAfterMs` field (M-908). The
// window is clamped to [tierResetRetryAfterFloor, tierResetRetryAfterCap]; the
// comparison stays in milliseconds so a nonsense huge value cannot overflow the
// duration conversion.
func tierResetFromRetryAfter(errMsg string, now time.Time) (time.Time, bool) {
	match := tierResetRetryAfterPattern.FindStringSubmatch(errMsg)
	if match == nil {
		return time.Time{}, false
	}
	ms, err := strconv.ParseInt(match[1], 10, 64)
	if err != nil || ms <= 0 {
		return time.Time{}, false
	}
	floorMs := int64(tierResetRetryAfterFloor / time.Millisecond)
	capMs := int64(tierResetRetryAfterCap / time.Millisecond)
	if ms < floorMs {
		ms = floorMs
	}
	if ms > capMs {
		ms = capMs
	}
	return now.Add(time.Duration(ms) * time.Millisecond), true
}

// tierResetFromISO handles "reset at YYYY-MM-DD HH:MM[:SS] UTC±N". groups are
// the ISO pattern's submatches: year, month, day, hour, minute, optional
// second, signed offset.
func tierResetFromISO(errMsg string, now time.Time) (time.Time, bool) {
	match := tierResetISOPattern.FindStringSubmatch(errMsg)
	if match == nil {
		return time.Time{}, false
	}
	year, yerr := strconv.Atoi(match[1])
	month, moerr := strconv.Atoi(match[2])
	day, derr := strconv.Atoi(match[3])
	hour, herr := strconv.Atoi(match[4])
	minute, mierr := strconv.Atoi(match[5])
	second := 0
	var serr error
	if match[6] != "" {
		second, serr = strconv.Atoi(match[6])
	}
	offset, ook := tierResetOffsetSeconds(match[7])
	if yerr != nil || moerr != nil || derr != nil || herr != nil || mierr != nil || serr != nil || !ook {
		return time.Time{}, false
	}
	if year < 1970 || month < 1 || month > 12 || day < 1 || day > 31 ||
		hour < 0 || hour > 23 || minute < 0 || minute > 59 || second < 0 || second > 59 {
		return time.Time{}, false
	}
	loc := time.FixedZone("", offset)
	at := time.Date(year, time.Month(month), day, hour, minute, second, 0, loc)
	// Reject a wall clock the calendar normalized away (Feb 30 → Mar 2).
	if at.Day() != day || int(at.Month()) != month {
		return time.Time{}, false
	}
	if !at.After(now) {
		return time.Time{}, false
	}
	if at.Sub(now) > tierResetMaxHorizon {
		return time.Time{}, false
	}
	return at.UTC(), true
}

// tierResetOffsetSeconds parses the "+N", "+NN", "+NNMM" and "+NN:MM" offsets
// a UTC-relative reset names.
func tierResetOffsetSeconds(text string) (int, bool) {
	text = strings.TrimSpace(text)
	if len(text) < 2 {
		return 0, false
	}
	sign := 1
	switch text[0] {
	case '+':
	case '-':
		sign = -1
	default:
		return 0, false
	}
	digits := strings.ReplaceAll(text[1:], ":", "")
	if len(digits) < 1 || len(digits) > 4 {
		return 0, false
	}
	hours := 0
	minutes := 0
	var err error
	switch {
	case len(digits) <= 2:
		hours, err = strconv.Atoi(digits)
	case len(digits) == 3:
		hours, err = strconv.Atoi(digits[:1])
		if err == nil {
			minutes, err = strconv.Atoi(digits[1:])
		}
	case len(digits) == 4:
		hours, err = strconv.Atoi(digits[:2])
		if err == nil {
			minutes, err = strconv.Atoi(digits[2:])
		}
	}
	if err != nil || hours > 14 || minutes > 59 {
		return 0, false
	}
	return sign * (hours*3600 + minutes*60), true
}

// tierResetFromDuration handles the "resets in 3d 15h" and "come back in 5h 8m" forms.
func tierResetFromDuration(errMsg string, now time.Time) (time.Time, bool) {
	match := tierResetDurationPattern.FindStringSubmatch(errMsg)
	if match == nil {
		return time.Time{}, false
	}
	if match[1] == "" && match[2] == "" && match[3] == "" {
		// "resets in" / "come back in" with no number says nothing usable.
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
