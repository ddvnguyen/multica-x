package service

// M-959 (S4): unit tests for the three session-cost formulas and the routing
// decisions they feed. Pure functions — no database, no clock.

import (
	"math"
	"testing"
	"time"

	"github.com/multica-ai/multica/server/pkg/taskfailure"
)

func closeTo(t *testing.T, got, want, tol float64, what string) {
	t.Helper()
	if math.Abs(got-want) > tol {
		t.Fatalf("%s: got %v, want %v (tol %v)", what, got, want, tol)
	}
}

func tokenConfig(input, output, cacheRead, cacheWrite, discount string) []byte {
	return []byte(`{` +
		`"input_per_1m_usd":` + input + `,` +
		`"output_per_1m_usd":` + output + `,` +
		`"cache_read_per_1m_usd":` + cacheRead + `,` +
		`"cache_write_per_1m_usd":` + cacheWrite + `,` +
		`"warm_cache_discount":` + discount + `}`)
}

func TestM959TokenQuotaCacheHitSavings(t *testing.T) {
	// M-1015: an explicit cache_read_per_1m_usd is the provider's own cache
	// price and is charged as-is — warm_cache_discount must not discount it
	// a second time.
	cfg := tokenConfig("3", "15", "1", "3", "0.75")
	got := ComputeSessionCost(CostModelTokenQuota, cfg,
		Usage{InputTokens: 500_000, CacheReadTokens: 500_000},
		0, nil, nil,
	)

	if got.CostModel != CostModelTokenQuota {
		t.Fatalf("cost model = %q, want token_quota", got.CostModel)
	}
	wantInput := float64(500_000) / 1_000_000 * 3
	wantCacheRead := float64(500_000) / 1_000_000 * 1
	closeTo(t, got.EstimatedUSD, wantInput+wantCacheRead, 1e-9, "estimated_usd")
	closeTo(t, got.WarmTokensUSD, wantCacheRead, 1e-9, "warm_tokens_usd")

	// Cache hit ratio: cache read over total input context.
	closeTo(t, got.CacheHitRatio, 0.5, 1e-9, "cache_hit_ratio")

	// A cold run with the same tokens but no cache read is MORE expensive.
	cold := ComputeSessionCost(CostModelTokenQuota, cfg,
		Usage{InputTokens: 1_000_000}, 0, nil, nil)
	if cold.EstimatedUSD <= got.EstimatedUSD {
		t.Fatalf("cold run %v should cost more than warm run %v (no cache saving)",
			cold.EstimatedUSD, got.EstimatedUSD)
	}
}

func TestM1015TokenQuotaUnsetCacheReadDerivesDiscountedPrice(t *testing.T) {
	// cache_read_per_1m_usd unset (0): derive the warm cache-read price from
	// input_per_1m_usd with warm_cache_discount applied once.
	cfg := tokenConfig("4", "15", "0", "0", "0.75")
	got := ComputeSessionCost(CostModelTokenQuota, cfg,
		Usage{CacheReadTokens: 500_000}, 0, nil, nil)
	// 0.5M * $4 * (1 - 0.75) = $0.5
	closeTo(t, got.EstimatedUSD, 0.5, 1e-9, "derived warm cache price")
	closeTo(t, got.WarmTokensUSD, 0.5, 1e-9, "warm_tokens_usd")

	// An explicit cache-read price must never be discounted again, even when
	// warm_cache_discount is at its maximum.
	explicit := tokenConfig("4", "15", "2", "0", "1.0")
	got = ComputeSessionCost(CostModelTokenQuota, explicit,
		Usage{CacheReadTokens: 1_000_000}, 0, nil, nil)
	closeTo(t, got.EstimatedUSD, 2, 1e-9, "explicit cache price not double-discounted")
}

func TestM1015PreSessionLeaseFailure(t *testing.T) {
	// Pre-session failures must never open/keep a paid hour_quota window.
	for _, tc := range []struct {
		reason string
		tools  bool
		bytes  int64
		want   bool
	}{
		{taskfailure.ReasonAgentProviderCapacityOrRateLimit.String(), false, 0, true},
		{taskfailure.ReasonAgentProviderQuotaLimit.String(), false, 0, true},
		{taskfailure.ReasonRuntimeOffline.String(), false, 0, true},
		{taskfailure.ReasonRuntimeRecovery.String(), false, 0, true},
		{taskfailure.ReasonAgentModelNotFoundOrUnavailable.String(), false, 0, true},
		{taskfailure.ReasonIdleWatchdog.String(), true, 0, true},
		{taskfailure.ReasonAgentProviderServerError.String(), true, 0, true},
		{taskfailure.ReasonAgentProviderAuthOrAccess.String(), true, 0, true},
		// A run that actually produced output/tools is a real session failure.
		{taskfailure.ReasonIdleWatchdog.String(), true, 120, false},
		{taskfailure.ReasonAgentProviderServerError.String(), false, 120, false},
		{taskfailure.ReasonAgentProviderServerError.String(), true, 120, false},
		{taskfailure.ReasonAgentProviderNetwork.String(), true, 0, false},
		{taskfailure.ReasonTimeout.String(), true, 0, false},
	} {
		if got := preSessionLeaseFailure(tc.reason, tc.tools, tc.bytes); got != tc.want {
			t.Errorf("preSessionLeaseFailure(%q, tools=%v, bytes=%d) = %v, want %v", tc.reason, tc.tools, tc.bytes, got, tc.want)
		}
	}
}

func TestM959TokenQuotaDefaultsAndClamp(t *testing.T) {
	// Empty config: all prices zero, discount default. The result must be zero
	// and must not panic — a tier configured with only cost_model prices as
	// "unknown", which the caller shows as such.
	got := ComputeSessionCost(CostModelTokenQuota, nil, Usage{InputTokens: 1_000_000}, 0, nil, nil)
	closeTo(t, got.EstimatedUSD, 0, 1e-12, "empty config cost")

	// A discount above 1 must not produce negative cost.
	over := tokenConfig("3", "15", "1", "3", "2.0")
	got = ComputeSessionCost(CostModelTokenQuota, over, Usage{CacheReadTokens: 1_000_000}, 0, nil, nil)
	if got.EstimatedUSD < 0 {
		t.Fatalf("negative cost from out-of-range discount: %v", got.EstimatedUSD)
	}
}

func TestM959HourQuotaLeaseAmortizationAndSunkRouting(t *testing.T) {
	cfg := []byte(`{"session_window_minutes":60,"credit_cost_usd":1.5,"min_remaining_minutes":5}`)

	// Cold: no open lease -> the full credit, which is what a cold route costs.
	cold := ComputeSessionCost(CostModelHourQuota, cfg, Usage{}, 0, nil, nil)
	closeTo(t, cold.EstimatedUSD, 1.5, 1e-9, "cold hour_quota cost")
	if !HourLeaseWouldOpen(CostModelHourQuota, cfg, nil) {
		t.Fatal("no lease should report an opening lease")
	}
	if HourLeaseIsSunk(CostModelHourQuota, cfg, nil) {
		t.Fatal("no lease must not report sunk cost")
	}

	// Open window with 40m left, 2 tasks served: marginal cost is the
	// amortized credit per task, and the route is sunk (pack into the hour).
	lease := &LeaseStats{
		Active:        true,
		RemainingSec:  40 * 60,
		TaskCount:     2,
		WindowMinutes: 60,
		CreditCostUSD: 1.5,
	}
	warm := ComputeSessionCost(CostModelHourQuota, cfg, Usage{}, 0, lease, nil)
	if warm.EstimatedUSD <= 0 {
		t.Fatalf("open lease must carry an amortized cost, got %v", warm.EstimatedUSD)
	}
	closeTo(t, warm.EstimatedUSD, 0.75, 1e-9, "amortized credit per task")
	if warm.LeaseRemainingSec != 40*60 {
		t.Errorf("lease remaining = %d, want %d", warm.LeaseRemainingSec, 40*60)
	}
	if warm.LeaseUtilizationPct != 33 {
		t.Errorf("lease utilization = %d, want 33", warm.LeaseUtilizationPct)
	}
	cost, ok := MarginalRoutingCost(CostModelHourQuota, cfg, Usage{}, 0, lease, nil)
	if !ok {
		t.Fatal("hour_quota route should be available")
	}
	if cost != 0 {
		t.Errorf("sunk marginal routing cost = %v, want 0", cost)
	}
	if !HourLeaseIsSunk(CostModelHourQuota, cfg, lease) {
		t.Error("40m remaining with a 5m floor should be sunk")
	}

	// Open but almost expired (2m left, below the 5m floor): not sunk, and the
	// router does not pack another task into a window that is about to end.
	almost := &LeaseStats{
		Active:        true,
		RemainingSec:  2 * 60,
		TaskCount:     1,
		WindowMinutes: 60,
		CreditCostUSD: 1.5,
	}
	if HourLeaseIsSunk(CostModelHourQuota, cfg, almost) {
		t.Error("2m remaining must not be sunk with a 5m floor")
	}
	if cost, _ := MarginalRoutingCost(CostModelHourQuota, cfg, Usage{}, 0, almost, nil); cost != 1.5 {
		t.Errorf("non-sunk marginal cost = %v, want full credit 1.5", cost)
	}
}

func TestM959HourQuotaWindowAndCreditDefaults(t *testing.T) {
	// Only the credit is set: window defaults to 60m, min-remaining to 5m.
	cfg := []byte(`{"credit_cost_usd":2.0}`)
	p := HourPricingFromConfig(ParseCostConfig(cfg))
	if p.SessionWindowMinutes != 60 || p.MinRemainingMinutes != 5 {
		t.Errorf("defaults not applied: %+v", p)
	}

	// A non-positive window must not produce an unbounded lease.
	bad := []byte(`{"session_window_minutes":0,"credit_cost_usd":1}`)
	p = HourPricingFromConfig(ParseCostConfig(bad))
	if p.SessionWindowMinutes <= 0 {
		t.Errorf("non-positive window accepted: %d", p.SessionWindowMinutes)
	}
}

func TestM959LocalPowerWattsDurationAndTelemetryOverride(t *testing.T) {
	cfg := []byte(`{"power_watts":300,"kwh_rate_usd":0.15}`)
	// 300W for 2h = 600Wh = 0.6kWh -> $0.09 at $0.15/kWh.
	got := ComputeSessionCost(CostModelLocalPower, cfg, Usage{}, 7200, nil, nil)
	closeTo(t, got.EnergyWh, 600, 1e-9, "energy_wh")
	closeTo(t, got.WattsUsed, 300, 1e-9, "watts_used")
	closeTo(t, got.EstimatedUSD, 0.09, 1e-9, "estimated_usd")

	// Host telemetry overrides the static tier watts: 1500W for 1h = 1500Wh.
	telemetry := &HostWatts{PowerWatts: 1500, Available: true}
	got = ComputeSessionCost(CostModelLocalPower, cfg, Usage{}, 3600, nil, telemetry)
	closeTo(t, got.EnergyWh, 1500, 1e-9, "telemetry energy_wh")
	closeTo(t, got.EstimatedUSD, 0.225, 1e-9, "telemetry estimated_usd")

	// Unknown duration must not fabricate a price.
	unknown := ComputeSessionCost(CostModelLocalPower, cfg, Usage{}, 0, nil, nil)
	closeTo(t, unknown.EnergyWh, 0, 1e-12, "unknown duration energy_wh")
	closeTo(t, unknown.EstimatedUSD, 0, 1e-12, "unknown duration cost")
	if unknown.WattsUsed != 300 {
		t.Errorf("watts should still be reported, got %v", unknown.WattsUsed)
	}
}

func TestM959LocalPowerDefaultsAndNonPositiveRate(t *testing.T) {
	// Empty config: 300W and $0.15/kWh defaults.
	got := ComputeSessionCost(CostModelLocalPower, nil, Usage{}, 3600, nil, nil)
	closeTo(t, got.EnergyWh, 300, 1e-9, "default energy_wh")
	closeTo(t, got.EstimatedUSD, 0.045, 1e-9, "default estimated_usd")

	// A zero rate would make every local run free; the default must stand.
	bad := []byte(`{"power_watts":300,"kwh_rate_usd":0}`)
	got = ComputeSessionCost(CostModelLocalPower, bad, Usage{}, 3600, nil, nil)
	closeTo(t, got.EstimatedUSD, 0.045, 1e-9, "zero rate should fall back to default")
}

func TestM959UnknownCostModelFallsBackToTokenQuota(t *testing.T) {
	if got := CostModelFromTier(""); got != CostModelTokenQuota {
		t.Errorf("empty cost model = %q, want token_quota", got)
	}
	if got := CostModelFromTier("nonsense"); got != CostModelTokenQuota {
		t.Errorf("invalid cost model = %q, want token_quota", got)
	}
	if !validCostModels[CostModelHourQuota] || validCostModels["HourQuota"] {
		t.Error("cost model validation is case-sensitive or incomplete")
	}
}

func TestM959LeaseFromRow(t *testing.T) {
	now := time.Now()
	row := LeaseFromRow(now.Add(-time.Minute), now.Add(59*time.Minute), 3, 600, 1.5, 60)
	if !row.Active {
		t.Fatal("lease should be active")
	}
	if row.RemainingSec < 58*60 || row.RemainingSec > 60*60 {
		t.Errorf("remaining = %d, want ~59-60m (59m window left after a 1m-old start)", row.RemainingSec)
	}
	if row.TaskCount != 3 || row.ActiveSeconds != 600 {
		t.Errorf("lease stats not carried: %+v", row)
	}

	expired := LeaseFromRow(now.Add(-time.Hour), now.Add(-time.Minute), 1, 0, 1.5, 60)
	if expired.Active {
		t.Error("expired lease should not be active")
	}
	if expired.RemainingSec != 0 {
		t.Errorf("expired remaining = %d, want 0", expired.RemainingSec)
	}

	noWindow := LeaseFromRow(now, now.Add(time.Hour), 0, 0, 1.5, 0)
	if noWindow.WindowMinutes != DefaultHourWindowMinutes {
		t.Errorf("window minutes = %d, want default %d", noWindow.WindowMinutes, DefaultHourWindowMinutes)
	}
}

func TestM959CostModelFromConfigParsesNumericStrings(t *testing.T) {
	// JSONB round-trips can turn a number into a string; the parser must accept
	// it so a stored price is not silently dropped to zero.
	cfg := []byte(`{"input_per_1m_usd":"3","output_per_1m_usd":"15"}`)
	p := TokenPricingFromConfig(ParseCostConfig(cfg))
	closeTo(t, p.InputPer1MUso, 3, 1e-12, "string input price")
	closeTo(t, p.OutputPer1MUso, 15, 1e-12, "string output price")
}

func TestM959MalformedConfigDoesNotPanic(t *testing.T) {
	// A truncated or non-object value must fall back to defaults, not error at
	// request time. The service would otherwise price a tier as free or crash.
	for _, raw := range [][]byte{
		nil,
		{},
		[]byte(`not json`),
		[]byte(`[]`),
		[]byte(`{"input_per_1m_usd": NaN}`),
	} {
		func() {
			defer func() {
				if r := recover(); r != nil {
					t.Fatalf("panic on config %q: %v", raw, r)
				}
			}()
			_ = ComputeSessionCost(CostModelTokenQuota, raw, Usage{InputTokens: 1000}, 60, nil, nil)
			_ = ComputeSessionCost(CostModelHourQuota, raw, Usage{}, 60, nil, nil)
			_ = ComputeSessionCost(CostModelLocalPower, raw, Usage{}, 60, nil, nil)
		}()
	}
}
