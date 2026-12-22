package service

// M-919: per-tier selection budget.
//
// An auto-tier run that is silent because the tier it was stamped on refuses
// work must move on in tens of seconds, not minutes, while a local model that
// is genuinely pre-filling a long prompt must be allowed to finish (Owner
// decisions 01a26e0d and 01a26f85). The compromise is a per-tier budget:
//
//   - cloud auto-tier            30s
//   - local auto-tier           120s   (quota_kinds contains "local")
//   - explicit #tier / no tier  150s   (DefaultAgentFirstOutputWatchdog, M-917)
//
// The daemon already owns the global 150s watchdog; this policy only shortens
// it for the auto-tier claim that carries the value. Both budgets are
// overridable from the environment so ops can tune them without a rebuild.

import (
	"os"
	"strings"
	"time"

	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

const (
	// DefaultTierCloudSelectTimeout is the silence budget for a cloud
	// auto-tier run (Owner decision 01a26f85: 30s per-tier selection).
	DefaultTierCloudSelectTimeout = 30 * time.Second
	// DefaultTierLocalSelectTimeout is the silence budget for a local
	// auto-tier run.
	DefaultTierLocalSelectTimeout = 240 * time.Second
	// DefaultTierHourQuotaSelectTimeout is the silence budget for an hour_quota
	// tier (e.g. Freebuff Desktop bridge).
	DefaultTierHourQuotaSelectTimeout = 90 * time.Second
	// DefaultTierWarmSelectTimeout is the silence budget for a warm cloud
	// auto-tier run.
	DefaultTierWarmSelectTimeout = 90 * time.Second
	// tierCloudSelectTimeoutEnv / tierLocalSelectTimeoutEnv / tierHourQuotaSelectTimeoutEnv / tierWarmSelectTimeoutEnv override.
	tierCloudSelectTimeoutEnv       = "MULTICA_TIER_CLOUD_SELECT_TIMEOUT"
	tierLocalSelectTimeoutEnv       = "MULTICA_TIER_LOCAL_SELECT_TIMEOUT"
	tierHourQuotaSelectTimeoutEnv   = "MULTICA_TIER_HOUR_QUOTA_SELECT_TIMEOUT"
	tierWarmSelectTimeoutEnv        = "MULTICA_TIER_WARM_SELECT_TIMEOUT"
)

// tierSelectTimeoutFromEnv reads one budget, falling back to def for an unset,
// malformed or non-positive value.
func tierSelectTimeoutFromEnv(key string, def time.Duration) time.Duration {
	raw := strings.TrimSpace(os.Getenv(key))
	if raw == "" {
		return def
	}
	d, err := time.ParseDuration(raw)
	if err != nil || d <= 0 {
		return def
	}
	return d
}

// tierQuotaKindLocal reports whether a tier's quota kinds name a local model.
func tierQuotaKindLocal(kinds []string) bool {
	for _, kind := range kinds {
		if strings.EqualFold(strings.TrimSpace(kind), "local") {
			return true
		}
	}
	return false
}

// TierFirstOutputTimeoutSec is the per-run silence budget for an auto-tier
// run, in whole seconds, or 0 when the global watchdog should apply.
//
// Only an auto-resolved tier run gets a budget: an explicit pick is the
// sender's instruction and keeps 150s (M-359/M-917), and a tier-less run has
// no selection phase to bound.
func TierFirstOutputTimeoutSec(tier db.ModelTier, explicit bool, isWarmResume bool) int {
	// 1. Per-tier override wins even on explicit picks if configured.
	if tier.FirstOutputTimeoutSec.Valid && tier.FirstOutputTimeoutSec.Int32 > 0 {
		return int(tier.FirstOutputTimeoutSec.Int32)
	}
	// 2. Explicit pick with NULL column: global 150s.
	if explicit {
		return 0
	}
	// 3. Local tier.
	if tierQuotaKindLocal(tier.QuotaKinds) || CostModelFromTier(tier.CostModel) == CostModelLocalPower {
		return int(tierSelectTimeoutFromEnv(tierLocalSelectTimeoutEnv, DefaultTierLocalSelectTimeout).Seconds())
	}
	// 4. hour_quota tier.
	if CostModelFromTier(tier.CostModel) == CostModelHourQuota {
		return int(tierSelectTimeoutFromEnv(tierHourQuotaSelectTimeoutEnv, DefaultTierHourQuotaSelectTimeout).Seconds())
	}
	// 5. Warm cloud auto-tier.
	if isWarmResume {
		return int(tierSelectTimeoutFromEnv(tierWarmSelectTimeoutEnv, DefaultTierWarmSelectTimeout).Seconds())
	}
	// 6. Cold cloud auto-tier.
	return int(tierSelectTimeoutFromEnv(tierCloudSelectTimeoutEnv, DefaultTierCloudSelectTimeout).Seconds())
}
