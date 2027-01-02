package service

// M-959 (S4): the three-regime session cost model and the routing decisions
// that follow from it.
//
// The three regimes price a session on the same tier from different evidence:
//
//   token_quota  the provider's token prices (input/output/cache-read/cache-
//                write) and how much of this session's context is warm. A warm
//                cache is the whole point of session reuse, so it is priced
//                here: a warm hit is a discount on the tokens the cache serves.
//   hour_quota   one paid 1-hour lease per (member, model). The credit is spent
//                when the lease opens, not per task, so a task inside an open
//                window has ~zero marginal routing cost: the router packs work
//                into the paid hour instead of paying for a second window.
//   local_power  the host's power draw (GPU/host telemetry watts, or the tier
//                default) times active wall-clock time at the workspace's
//                electricity rate. External quota burn is zero.
//
// The package is pure (no I/O) so the routing rules below are unit-testable
// without a database; the lease rows themselves are read through the generated
// queries in tier_session_lease.sql.
//
// Schema (migration 959): model_tier.cost_model + model_tier.cost_config (JSONB
// of typed parameters per regime), and tier_session_lease (the lease ledger).

import (
	"context"
	"encoding/json"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// The three cost models. Kept as typed constants so a bad value from the
// database or the editor is a typed check, not a string comparison.
const (
	CostModelTokenQuota = "token_quota"
	CostModelHourQuota  = "hour_quota"
	CostModelLocalPower = "local_power"
)

// costModelRejects is the CHECK on model_tier.cost_model; the Go validator
// must accept exactly the same set.
var validCostModels = map[string]bool{
	CostModelTokenQuota: true,
	CostModelHourQuota:  true,
	CostModelLocalPower: true,
}

// Defaults from the M-959 brief, used when a regime's parameter is absent or
// not a usable number. They keep a tier configured with only cost_model
// priceable instead of silently costing zero.
const (
	DefaultWarmCacheDiscount                = 0.75
	DefaultHourWindowMinutes                = 60
	DefaultMinRemainingMinutes              = 5
	DefaultHourQuotaPackMinRemainingMinutes = 10
	HourQuotaColdStartMinDifficulty         = 3
	DefaultLocalPowerWatts                  = 300
	DefaultLocalKwhRateUSD                  = 0.15
)

// TokenPricing is the token_quota regime: per-million USD prices. Zero for a
// field the provider does not charge (e.g. cache writes on a provider with
// prompt-cache write-in-price) reads as free, which is the provider's price,
// not a default.
type TokenPricing struct {
	InputPer1MUso      float64
	OutputPer1MUso     float64
	CacheReadPer1MUso  float64
	CacheWritePer1MUso float64
	WarmCacheDiscount  float64 // fraction off warm cache tokens, default 0.75
}

// HourPricing is the hour_quota regime: one paid window per (member, model).
type HourPricing struct {
	SessionWindowMinutes int64   // default 60
	CreditCostUSD        float64 // the paid cost of one window
	MinRemainingMinutes  int64   // default 5; remaining < this is not "worth packing"
}

// LocalPricing is the local_power regime: host power at an electricity rate.
type LocalPricing struct {
	PowerWatts float64 // default 300; overridden by host telemetry
	KwhRateUSD float64 // default 0.15
}

// Usage is one run's measured token counts. Cache counts are separate so the
// cache discount applies only to what the cache actually served.
type Usage struct {
	InputTokens      int64
	OutputTokens     int64
	CacheReadTokens  int64
	CacheWriteTokens int64
}

// LeaseStats is the open-window state the hour_quota router needs. Zero/nil
// means no open lease.
type LeaseStats struct {
	Active        bool
	RemainingSec  int64
	TaskCount     int64
	ActiveSeconds int64
	WindowMinutes int64
	CreditCostUSD float64
}

// HostWatts is the runtime's measured power draw (agent_runtime.host_telemetry,
// migration 951). When present it overrides the tier's static default.
type HostWatts struct {
	PowerWatts float64
	Available  bool
}

// SessionCostBreakdown is the per-session price and the parts that explain it.
// The execution log and the runs dialog render these; the router only needs
// EstimatedUSD plus the regime-specific fields.
type SessionCostBreakdown struct {
	CostModel    string  `json:"cost_model"`
	EstimatedUSD float64 `json:"estimated_usd"`
	// token_quota
	CacheHitRatio float64 `json:"cache_hit_ratio,omitempty"`
	WarmTokensUSD float64 `json:"warm_tokens_usd,omitempty"`
	// hour_quota
	LeaseUtilizationPct int64   `json:"lease_utilization_pct,omitempty"`
	LeaseRemainingSec   int64   `json:"lease_remaining_sec,omitempty"`
	LeaseCreditUSD      float64 `json:"lease_credit_usd,omitempty"`
	// local_power
	EnergyWh  float64 `json:"energy_wh,omitempty"`
	WattsUsed float64 `json:"watts_used,omitempty"`
}

// ParseCostConfig decodes a tier's cost_config JSONB. An empty or malformed
// object yields the regime defaults (all-zero parameters), so a tier that
// predates M-959 prices with the built-ins rather than erroring at runtime.
func ParseCostConfig(raw []byte) map[string]json.RawMessage {
	if len(raw) == 0 {
		return map[string]json.RawMessage{}
	}
	decoded := map[string]json.RawMessage{}
	if err := json.Unmarshal(raw, &decoded); err != nil {
		return map[string]json.RawMessage{}
	}
	return decoded
}

func rawFloat(fields map[string]json.RawMessage, key string) (float64, bool) {
	raw, ok := fields[key]
	if !ok {
		return 0, false
	}
	var f float64
	if err := json.Unmarshal(raw, &f); err != nil {
		// A numeric string ("0.5") is what a JSONB round-trip through a
		// text column can produce; accept it rather than dropping the price.
		var s string
		if err2 := json.Unmarshal(raw, &s); err2 == nil {
			if parsed, err3 := strconv.ParseFloat(strings.TrimSpace(s), 64); err3 == nil {
				return parsed, true
			}
		}
		return 0, false
	}
	return f, true
}

func rawInt(fields map[string]json.RawMessage, key string) (int64, bool) {
	f, ok := rawFloat(fields, key)
	if !ok {
		return 0, false
	}
	return int64(math.Round(f)), true
}

// TokenPricingFromConfig reads the token_quota parameters. Missing keys fall
// back to the documented defaults for the discount; zero prices are kept as
// zero (an unpaid token type is not the same as a missing one).
func TokenPricingFromConfig(fields map[string]json.RawMessage) TokenPricing {
	p := TokenPricing{
		InputPer1MUso:      mustFloat(fields, "input_per_1m_usd"),
		OutputPer1MUso:     mustFloat(fields, "output_per_1m_usd"),
		CacheReadPer1MUso:  mustFloat(fields, "cache_read_per_1m_usd"),
		CacheWritePer1MUso: mustFloat(fields, "cache_write_per_1m_usd"),
		WarmCacheDiscount:  DefaultWarmCacheDiscount,
	}
	if v, ok := rawFloat(fields, "warm_cache_discount"); ok {
		// Clamp: a discount above 1 would make warm tokens negative, below 0
		// would charge for a cache hit. Both are editor/database typos.
		if v >= 0 && v <= 1 {
			p.WarmCacheDiscount = v
		}
	}
	return p
}

// HourPricingFromConfig reads the hour_quota parameters and applies the
// defaults. A non-positive window or credit is replaced by the default: an
// infinite window or a free lease would break the one-window-per-hour
// invariant the router relies on.
func HourPricingFromConfig(fields map[string]json.RawMessage) HourPricing {
	p := HourPricing{
		SessionWindowMinutes: DefaultHourWindowMinutes,
		MinRemainingMinutes:  DefaultMinRemainingMinutes,
	}
	if v, ok := rawInt(fields, "session_window_minutes"); ok && v > 0 {
		p.SessionWindowMinutes = v
	}
	p.CreditCostUSD = mustFloat(fields, "credit_cost_usd")
	if v, ok := rawInt(fields, "min_remaining_minutes"); ok && v >= 0 {
		p.MinRemainingMinutes = v
	}
	return p
}

// LocalPricingFromConfig reads the local_power parameters and applies the
// defaults. A non-positive watts/rate falls back to the default rather than
// producing a zero-cost run on a real GPU.
func LocalPricingFromConfig(fields map[string]json.RawMessage) LocalPricing {
	p := LocalPricing{
		PowerWatts: DefaultLocalPowerWatts,
		KwhRateUSD: DefaultLocalKwhRateUSD,
	}
	if v, ok := rawFloat(fields, "power_watts"); ok && v > 0 {
		p.PowerWatts = v
	}
	if v, ok := rawFloat(fields, "kwh_rate_usd"); ok && v > 0 {
		p.KwhRateUSD = v
	}
	return p
}

func mustFloat(fields map[string]json.RawMessage, key string) float64 {
	v, _ := rawFloat(fields, key)
	return v
}

// CostModelFromTier reads the tier's cost_model, falling back to
// token_quota for a row predating migration 959 (the column defaults there,
// but a restored/rolled-back row may still carry ”).
func CostModelFromTier(costModel string) string {
	if validCostModels[costModel] {
		return costModel
	}
	return CostModelTokenQuota
}

// ComputeSessionCost prices one session. It is pure: the caller reads the tier
// row and, for hour_quota, the open lease; everything here is arithmetic on
// the arguments.
//
//	durationSec is the run's active wall-clock duration (0 when unknown, which
//	  for local_power yields 0 Wh — an unknown measurement is reported as 0 so
//	  the execution log can show it as unmeasured rather than as a free run).
//	hostWatts overrides the tier's static power when the runtime reported it.
func ComputeSessionCost(
	costModel string,
	costConfig []byte,
	usage Usage,
	durationSec int64,
	lease *LeaseStats,
	hostWatts *HostWatts,
) SessionCostBreakdown {
	model := CostModelFromTier(costModel)
	fields := ParseCostConfig(costConfig)
	breakdown := SessionCostBreakdown{CostModel: model}

	switch model {
	case CostModelHourQuota:
		return computeHourQuotaCost(HourPricingFromConfig(fields), lease, breakdown)
	case CostModelLocalPower:
		return computeLocalPowerCost(LocalPricingFromConfig(fields), durationSec, hostWatts, breakdown)
	default:
		return computeTokenQuotaCost(TokenPricingFromConfig(fields), usage, breakdown)
	}
}

// computeTokenQuotaCost prices input + output + cache reads + cache writes,
// with the warm-cache discount applied to the cache tokens that a warm session
// actually served. CacheHitRatio is the share of input context that was cache
// read, so the breakdown shows why a warm session is cheaper.
func computeTokenQuotaCost(p TokenPricing, usage Usage, b SessionCostBreakdown) SessionCostBreakdown {
	price := func(tokens int64, per1MUSD float64) float64 {
		if tokens <= 0 || per1MUSD <= 0 {
			return 0
		}
		return float64(tokens) / 1_000_000 * per1MUSD
	}
	// M-1015: an explicit cache_read_per_1m_usd is already the provider's
	// discounted cache price, so it is charged as-is — the warm-cache
	// discount must never discount it a second time. Only when the tier left
	// the cache-read price unset do we derive it from input_per_1m_usd with
	// the warm-cache discount (the warm session's cache hit price).
	inputUSD := price(usage.InputTokens, p.InputPer1MUso)
	outputUSD := price(usage.OutputTokens, p.OutputPer1MUso)
	cacheReadUSD := price(usage.CacheReadTokens, p.CacheReadPer1MUso)
	if p.CacheReadPer1MUso <= 0 {
		cacheReadUSD = price(usage.CacheReadTokens, p.InputPer1MUso*(1-clamp01(p.WarmCacheDiscount)))
	}
	cacheWriteUSD := price(usage.CacheWriteTokens, p.CacheWritePer1MUso)

	b.CacheHitRatio = cacheHitRatio(usage)
	b.WarmTokensUSD = cacheReadUSD
	b.EstimatedUSD = inputUSD + outputUSD + cacheReadUSD + cacheWriteUSD
	return b
}

// cacheHitRatio is cache-read tokens over total input context. 0 when there
// is no input, so a fresh run reads as 0 rather than as "fully cached".
func cacheHitRatio(usage Usage) float64 {
	total := usage.InputTokens + usage.CacheReadTokens + usage.CacheWriteTokens
	if total <= 0 {
		return 0
	}
	return float64(usage.CacheReadTokens) / float64(total)
}

// computeHourQuotaCost prices one task inside its window. The credit was spent
// when the lease opened, so the task's marginal routing cost is zero while the
// window is open; the reported cost is the amortized share of the credit by
// task count, which is what makes the router prefer packing into an open
// window over opening a second one.
func computeHourQuotaCost(p HourPricing, lease *LeaseStats, b SessionCostBreakdown) SessionCostBreakdown {
	b.LeaseRemainingSec = 0
	b.LeaseUtilizationPct = 0
	b.LeaseCreditUSD = p.CreditCostUSD
	if lease == nil || !lease.Active {
		// Cold: the lease does not exist yet, so this task's cost is the full
		// credit it will cause. The router compares that against a warm tier
		// and a token/local tier before opening one.
		b.EstimatedUSD = p.CreditCostUSD
		return b
	}
	b.LeaseRemainingSec = lease.RemainingSec
	if lease.WindowMinutes > 0 {
		used := lease.WindowMinutes*60 - lease.RemainingSec
		if used < 0 {
			used = 0
		}
		total := lease.WindowMinutes * 60
		b.LeaseUtilizationPct = int64(math.Round(float64(used) / float64(total) * 100))
	}
	if lease.TaskCount > 0 {
		b.EstimatedUSD = p.CreditCostUSD / float64(lease.TaskCount)
	} else {
		// Opened but not yet counted (the opening task touches it in the same
		// transaction); charge the full credit once so the row is never free.
		b.EstimatedUSD = p.CreditCostUSD
	}
	return b
}

// computeLocalPowerCost prices the host's power draw. Wh = watts * hours;
// USD = Wh / 1000 * rate. Host telemetry wins over the tier default.
func computeLocalPowerCost(p LocalPricing, durationSec int64, hostWatts *HostWatts, b SessionCostBreakdown) SessionCostBreakdown {
	watts := p.PowerWatts
	if hostWatts != nil && hostWatts.Available && hostWatts.PowerWatts > 0 {
		watts = hostWatts.PowerWatts
	}
	b.WattsUsed = watts
	if durationSec <= 0 {
		// Unknown duration: report the draw but not an energy total, so the log
		// shows "watts only" instead of a fabricated price.
		b.EstimatedUSD = 0
		b.EnergyWh = 0
		return b
	}
	hours := float64(durationSec) / 3600
	b.EnergyWh = watts * hours
	b.EstimatedUSD = b.EnergyWh / 1000 * p.KwhRateUSD
	return b
}

// clamp01 constrains a discount fraction to [0,1].
func clamp01(v float64) float64 {
	if v < 0 {
		return 0
	}
	if v > 1 {
		return 1
	}
	return v
}

// MarginalRoutingCost is the effective routing cost the resolver compares
// across tiers (the M-959 brief's effectiveRoutingCost):
//
//   - token_quota: base cost, discounted when a warm session exists (the cache
//     discount is already inside ComputeSessionCost; this returns the priced
//     cost so the caller passes the priced value).
//   - hour_quota: when an unexpired lease has >= min_remaining_minutes left,
//     the marginal cost is 0 — pack the work into the paid hour. Otherwise the
//     cold cost is the credit (opening a window), which the router compares
//     against a free/cheaper tier before opening one.
//   - local_power: the run's energy cost; zero external quota burn.
//
// It returns the cost and whether the tier can take the work at all: a cold
// hour_quota tier with a positive min_remaining_minutes gate still opens a
// lease, which the router may decline. The boolean is false only when the
// regime is invalid (the caller then treats it as capacity-unavailable).
func MarginalRoutingCost(
	model string,
	costConfig []byte,
	usage Usage,
	durationSec int64,
	lease *LeaseStats,
	hostWatts *HostWatts,
) (float64, bool) {
	b := ComputeSessionCost(model, costConfig, usage, durationSec, lease, hostWatts)
	switch CostModelFromTier(model) {
	case CostModelHourQuota:
		p := HourPricingFromConfig(ParseCostConfig(costConfig))
		if lease != nil && lease.Active && lease.RemainingSec >= p.MinRemainingMinutes*60 {
			// Sunk: the paid hour is open and has time left. Marginal cost 0.
			return 0, true
		}
		if lease != nil && lease.Active {
			// Open but too little time left: starting a new window is not
			// justified by the minutes remaining, so charge the full credit.
			return p.CreditCostUSD, true
		}
		// Cold: the cost of opening a window, so a cheaper tier wins when the
		// router prefers it (brief: don't open a 1h lease for tiny work).
		return p.CreditCostUSD, true
	case CostModelLocalPower:
		return b.EstimatedUSD, true
	default:
		return b.EstimatedUSD, true
	}
}

// HourLeaseWouldOpen reports whether starting work on this tier now would open
// a new paid window (no unexpired lease). The router uses it to apply the
// brief's "avoid opening a new paid 1-hour session for tiny/low-priority
// tasks when a free/cheaper tier is available".
func HourLeaseWouldOpen(model string, costConfig []byte, lease *LeaseStats) bool {
	if CostModelFromTier(model) != CostModelHourQuota {
		return false
	}
	return lease == nil || !lease.Active
}

// HourLeaseIsSunk reports whether an open lease has at least min remaining
// minutes, i.e. work inside it is marginal-cost zero.
func HourLeaseIsSunk(model string, costConfig []byte, lease *LeaseStats) bool {
	if CostModelFromTier(model) != CostModelHourQuota || lease == nil || !lease.Active {
		return false
	}
	p := HourPricingFromConfig(ParseCostConfig(costConfig))
	return lease.RemainingSec >= p.MinRemainingMinutes*60
}

// isPaidHourQuota reports whether an hour_quota tier actually spends paid
// credits (credit_cost_usd > 0 in cost_config). Migration 959 marks every
// freebuff-provider tier as hour_quota, including free ones (solar-mini,
// beam); only paid tiers should be cold-start-gated or warm-window-packed
// for credit efficiency (M-1331).
func isPaidHourQuota(costModel string, costConfig []byte) bool {
	if CostModelFromTier(costModel) != CostModelHourQuota {
		return false
	}
	p := HourPricingFromConfig(ParseCostConfig(costConfig))
	return p.CreditCostUSD > 0
}

// isSingleSlotHourQuota reports whether a tier/member represents a shared
// single-slot hour_quota runtime (e.g. Freebuff 0ca44a4e) where occupancy
// across ALL agents and tiers bound to that runtime must be capped at 1 (M-1331).
func isSingleSlotHourQuota(costModel string, providerSlots int32) bool {
	return CostModelFromTier(costModel) == CostModelHourQuota && providerSlots <= 1
}

// ShouldPackHourQuotaWarmWindow reports whether an active PAID hour_quota lease
// has enough time left (> minRemainingMinutes, default 10m) to pack another
// hard/important card (difficulty >= HourQuotaColdStartMinDifficulty) into the
// already-paid warm window before it expires (M-1331).
func ShouldPackHourQuotaWarmWindow(costModel string, costConfig []byte, lease *LeaseStats, difficulty int) bool {
	if !isPaidHourQuota(costModel, costConfig) || lease == nil || !lease.Active {
		return false
	}
	if difficulty < HourQuotaColdStartMinDifficulty {
		return false
	}
	minMin := DefaultHourQuotaPackMinRemainingMinutes
	if v, ok := rawInt(ParseCostConfig(costConfig), "min_remaining_minutes"); ok && v > int64(minMin) {
		minMin = int(v)
	}
	return lease.RemainingSec > int64(minMin)*60
}

// BlockHourQuotaColdStart reports whether auto-routing must refuse to open a
// cold PAID hour_quota credit window for this task (M-1331). Free hour_quota
// tiers (credit_cost_usd <= 0, e.g. solar-mini/beam) are never blocked. Cold
// paid windows are reserved for hard/important work (high/urgent or difficulty >= 3).
func BlockHourQuotaColdStart(costModel string, costConfig []byte, lease *LeaseStats, difficulty int) bool {
	if !isPaidHourQuota(costModel, costConfig) {
		return false
	}
	if !HourLeaseWouldOpen(costModel, costConfig, lease) {
		return false
	}
	return difficulty < HourQuotaColdStartMinDifficulty
}

// filterColdHourQuotaForDifficulty removes cold PAID hour_quota tiers when the
// task difficulty is below HourQuotaColdStartMinDifficulty so trivial/routine
// tasks never open a paid 60-minute credit window (M-1331). If every eligible
// tier would be filtered out, it keeps the original slice so the role does not
// starve into tier_exhausted.
func filterColdHourQuotaForDifficulty(tiers []db.ModelTier, leaseOf func(db.ModelTier) *LeaseStats, difficulty int) []db.ModelTier {
	out := make([]db.ModelTier, 0, len(tiers))
	for _, t := range tiers {
		var lease *LeaseStats
		if leaseOf != nil {
			lease = leaseOf(t)
		}
		if BlockHourQuotaColdStart(t.CostModel, t.CostConfig, lease, difficulty) {
			continue
		}
		out = append(out, t)
	}
	if len(out) == 0 {
		return tiers
	}
	return out
}

// prioritizePackableHourQuota stably moves active warm-window hour_quota tiers
// with >10m remaining ahead of other candidates for hard/important cards so
// queued high/urgent work packs into the ticking paid window first (M-1331).
func prioritizePackableHourQuota(tiers []db.ModelTier, leaseOf func(db.ModelTier) *LeaseStats, difficulty int) []db.ModelTier {
	if difficulty < HourQuotaColdStartMinDifficulty || leaseOf == nil || len(tiers) <= 1 {
		return tiers
	}
	pack := make([]db.ModelTier, 0, len(tiers))
	rest := make([]db.ModelTier, 0, len(tiers))
	for _, t := range tiers {
		if ShouldPackHourQuotaWarmWindow(t.CostModel, t.CostConfig, leaseOf(t), difficulty) {
			pack = append(pack, t)
		} else {
			rest = append(rest, t)
		}
	}
	if len(pack) == 0 {
		return tiers
	}
	return append(pack, rest...)
}

// LeaseFromRow builds LeaseStats from a tier_session_lease row (as returned by
// the generated queries). A nil row means no open lease.
func LeaseFromRow(started, expiresAt time.Time, taskCount, activeSeconds int64, creditUSD float64, windowMinutes int64) *LeaseStats {
	if windowMinutes <= 0 {
		windowMinutes = DefaultHourWindowMinutes
	}
	remaining := int64(time.Until(expiresAt).Seconds())
	if remaining < 0 {
		remaining = 0
	}
	return &LeaseStats{
		Active:        remaining > 0,
		RemainingSec:  remaining,
		TaskCount:     taskCount,
		ActiveSeconds: activeSeconds,
		WindowMinutes: windowMinutes,
		CreditCostUSD: creditUSD,
	}
}

// IsValidCostModel reports whether s is one of the three regimes. The
// handler validates editor input with it so a bad value is a 400 at save
// time, not a silent token_quota fallback at routing time.
func IsValidCostModel(s string) bool {
	return validCostModels[s]
}

// ClampHourQuotaSlots enforces the hour_quota invariant (one paid session
// per (member, model) window): provider_slots is exactly 1 and a warm
// resume must never burst past the single paid session, so
// resume_concurrency is 0. Other regimes pass through untouched. The
// handler clamps rather than rejects (M-959 decision, stated in the PR) so
// a stale editor payload cannot strand a tier uneditable.
func ClampHourQuotaSlots(costModel string, providerSlots, resumeConcurrency int32) (int32, int32) {
	if CostModelFromTier(costModel) == CostModelHourQuota {
		return 1, 0
	}
	return providerSlots, resumeConcurrency
}

// EffectiveRoutingCost is the sortable per-tier cost the resolver ladder
// compares (the brief's effectiveRoutingCost). tierCost is the stored
// model_tier.cost proxy for one run; known=false means unknown (+Inf: an
// unconfigured cost must never sort as free, M-888).
//
//   - hour_quota: a sunk open lease (>= min remaining) routes at 0 so work
//     packs into the paid hour; a cold tier routes at its credit cost when
//     configured, else at the stored cost — a cheaper/free tier therefore
//     wins over opening a new paid hour.
//   - local_power: a stored cost wins; otherwise the estimated price of a
//     one-hour run at the configured watts/rate is the proxy (zero external
//     quota burn is already reflected in how small that figure is next to a
//     paid token tier, and the quality floor still gates eligibility).
//   - token_quota: the stored cost. The warm-cache discount prices actual
//     usage in ComputeSessionCost; at routing time there is no usage yet,
//     and warm affinity (M-935) already preempts the ladder for a genuinely
//     warm session.
func EffectiveRoutingCost(tierCost float64, known bool, costModel string, costConfig []byte, lease *LeaseStats) float64 {
	switch CostModelFromTier(costModel) {
	case CostModelHourQuota:
		if HourLeaseIsSunk(costModel, costConfig, lease) {
			return 0
		}
		p := HourPricingFromConfig(ParseCostConfig(costConfig))
		if p.CreditCostUSD > 0 {
			return p.CreditCostUSD
		}
		// M-1015: an unconfigured cold hour_quota tier must never route at
		// cost 0 — 0 is reserved for a sunk open lease, and a free-looking
		// cold tier would make the router open a paid hour for tiny work.
		// Only a positive stored cost stands in for the missing credit.
		if known && tierCost > 0 {
			return tierCost
		}
		return math.Inf(1)
	case CostModelLocalPower:
		if known {
			return tierCost
		}
		return ComputeSessionCost(costModel, costConfig, Usage{}, 3600, nil, nil).EstimatedUSD
	default:
		if known {
			return tierCost
		}
		return math.Inf(1)
	}
}

// HostWattsFromTelemetry extracts a measured power draw from a runtime's
// host_telemetry JSONB (migration 951). The daemon's heartbeat snapshot is a
// free-form map; the power keys are recognised opportunistically and an
// absent/unusable value reports unavailable so the tier default stands.
func HostWattsFromTelemetry(raw []byte) HostWatts {
	if len(raw) == 0 {
		return HostWatts{}
	}
	fields := ParseCostConfig(raw)
	for _, key := range []string{"power_watts", "gpu_power_watts", "host_power_watts", "watts"} {
		if v, ok := rawFloat(fields, key); ok && v > 0 {
			return HostWatts{PowerWatts: v, Available: true}
		}
	}
	return HostWatts{}
}

// hourQuotaLeaseModel returns the (member, model) key the hour_quota lease
// ledger uses for a task: the run's stamped model override, else the tier's
// default model.
func hourQuotaLeaseModel(t db.AgentTaskQueue, tier db.ModelTier) string {
	if t.ModelOverride.Valid && t.ModelOverride.String != "" {
		return t.ModelOverride.String
	}
	return tier.Model
}

// createHourQuotaLeaseRow opens one paid window for (member, model), starting
// at the task's start (or created_at) and expiring one configured window later.
func createHourQuotaLeaseRow(ctx context.Context, qtx *db.Queries, tier db.ModelTier, t db.AgentTaskQueue, model string, pricing HourPricing, sessionID string) (db.TierSessionLease, error) {
	started := time.Now()
	if t.StartedAt.Valid {
		started = t.StartedAt.Time
	} else if t.CreatedAt.Valid {
		started = t.CreatedAt.Time
	}
	var credit pgtype.Numeric
	if pricing.CreditCostUSD > 0 {
		if serr := credit.Scan(strconv.FormatFloat(pricing.CreditCostUSD, 'f', -1, 64)); serr != nil {
			return db.TierSessionLease{}, serr
		}
	}
	var extSession pgtype.Text
	if sessionID != "" {
		extSession = pgtype.Text{String: sessionID, Valid: true}
	}
	return qtx.CreateTierSessionLease(ctx, db.CreateTierSessionLeaseParams{
		WorkspaceID:       tier.WorkspaceID,
		TierID:            tier.ID,
		TierMemberID:      t.TierMemberID,
		RuntimeID:         t.RuntimeID,
		Model:             model,
		ExternalSessionID: extSession,
		StartedAt:         pgtype.Timestamptz{Time: started, Valid: true},
		ExpiresAt:         pgtype.Timestamptz{Time: started.Add(time.Duration(pricing.SessionWindowMinutes) * time.Minute), Valid: true},
		CreditCostUsd:     credit,
	})
}

// openTierSessionLeaseForTask opens the hour_quota paid window when a task
// starts (claim -> running), instead of waiting for the terminal report: the
// lease is visible while the run is in flight (so the router can pack work
// into the paid hour and the read path can show utilization) and a terminal
// touch then just joins it. Best-effort: a ledger failure never blocks the
// task start.
func openTierSessionLeaseForTask(ctx context.Context, qtx *db.Queries, t db.AgentTaskQueue) error {
	if qtx == nil || !t.TierID.Valid || !t.TierMemberID.Valid || !t.RuntimeID.Valid {
		return nil
	}
	tier, err := qtx.GetModelTierByID(ctx, t.TierID)
	if err != nil {
		return err
	}
	if CostModelFromTier(tier.CostModel) != CostModelHourQuota {
		return nil
	}
	model := hourQuotaLeaseModel(t, tier)
	if _, err := qtx.OpenTierSessionLease(ctx, db.OpenTierSessionLeaseParams{
		TierMemberID: t.TierMemberID,
		Model:        model,
	}); err == nil {
		return nil
	}
	pricing := HourPricingFromConfig(ParseCostConfig(tier.CostConfig))
	_, err = createHourQuotaLeaseRow(ctx, qtx, tier, t, model, pricing, "")
	return err
}

// rollbackHourQuotaLeaseForTask drops the paid window opened at task start
// when the run failed before any provider session began (429 / runtime
// offline / ghost completion): such a failure must not burn a 60m lease. It
// only deletes a window that no task has completed into (task_count = 0) and
// that this task's start opened.
func rollbackHourQuotaLeaseForTask(ctx context.Context, qtx *db.Queries, t db.AgentTaskQueue) error {
	if qtx == nil || !t.TierID.Valid || !t.TierMemberID.Valid {
		return nil
	}
	tier, err := qtx.GetModelTierByID(ctx, t.TierID)
	if err != nil {
		return err
	}
	if CostModelFromTier(tier.CostModel) != CostModelHourQuota {
		return nil
	}
	model := hourQuotaLeaseModel(t, tier)
	started := time.Now()
	if t.StartedAt.Valid {
		started = t.StartedAt.Time
	} else if t.CreatedAt.Valid {
		started = t.CreatedAt.Time
	}
	_, err = qtx.DeleteEmptyTierSessionLease(ctx, db.DeleteEmptyTierSessionLeaseParams{
		TierMemberID: t.TierMemberID,
		Model:        model,
		StartedAt:    pgtype.Timestamptz{Time: started, Valid: true},
	})
	return err
}

// preSessionLeaseFailure reports whether a failed run ended before any
// provider session began — a rate-limit/quota refusal (429), a runtime that
// went offline, an idle watchdog stop with no tool call or output, or a
// zero-output ghost completion. Such a failure must never leave a paid
// hour_quota window behind; a failure after the session started still touches
// the lease (the provider was actually used).
func preSessionLeaseFailure(failureReason string, noToolCallsStarted bool, outputBytes int64) bool {
	return tierCooldownReasons[failureReason] ||
		tierRuntimeDownReasons[failureReason] ||
		tierIdleWatchdogWastedRun(failureReason, noToolCallsStarted, outputBytes) ||
		selectionRefusalCooldown(failureReason, noToolCallsStarted && outputBytes <= 0)
}

// touchHourQuotaLease is the M-959 lease ledger write on a terminal task
// (complete or fail): a run on an hour_quota tier/member either joins the
// member's open paid window (touch: +1 task, +active seconds, window never
// extended) or opens it (started at the run's start, expiring one window
// later) when none is open. Best-effort by contract: the caller ignores the
// error so a ledger failure can never roll back task completion — the
// resolver treats a missing row as a cold tier, the safe direction.
//
// qtx is the caller's transaction queries when inside one (complete/fail),
// so the ledger write commits atomically with the status flip.
func touchHourQuotaLease(ctx context.Context, qtx *db.Queries, t db.AgentTaskQueue, sessionID string) error {
	if qtx == nil || !t.TierID.Valid || !t.TierMemberID.Valid || !t.RuntimeID.Valid {
		return nil
	}
	tier, err := qtx.GetModelTierByID(ctx, t.TierID)
	if err != nil {
		return err
	}
	if CostModelFromTier(tier.CostModel) != CostModelHourQuota {
		return nil
	}
	pricing := HourPricingFromConfig(ParseCostConfig(tier.CostConfig))
	model := hourQuotaLeaseModel(t, tier)
	var activeSeconds int64
	if t.StartedAt.Valid && t.CompletedAt.Valid {
		if d := int64(t.CompletedAt.Time.Sub(t.StartedAt.Time).Seconds()); d > 0 {
			activeSeconds = d
		}
	}
	open, err := qtx.OpenTierSessionLease(ctx, db.OpenTierSessionLeaseParams{
		TierMemberID: t.TierMemberID,
		Model:        model,
	})
	if err != nil {
		// No open window: open one for this run.
		created, cerr := createHourQuotaLeaseRow(ctx, qtx, tier, t, model, pricing, sessionID)
		if cerr != nil {
			return cerr
		}
		open = created
	}
	return qtx.TouchTierSessionLease(ctx, db.TouchTierSessionLeaseParams{
		ID:            open.ID,
		ActiveSeconds: int32(activeSeconds),
	})
}

// FormatCostModel is the Settings UI label for a cost model.
func FormatCostModel(m string) string {
	switch CostModelFromTier(m) {
	case CostModelHourQuota:
		return "Hour on quota"
	case CostModelLocalPower:
		return "Power on local"
	default:
		return "Token on quota"
	}
}
