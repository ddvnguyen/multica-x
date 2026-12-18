package service

// M-959 (S4): routing-level tests for the effective-cost ladder and the
// hour_quota slot invariant. Pure functions, no database.

import (
	"math"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

func mustNumeric(t *testing.T, s string) pgtype.Numeric {
	t.Helper()
	var n pgtype.Numeric
	if err := n.Scan(s); err != nil {
		t.Fatalf("numeric %q: %v", s, err)
	}
	return n
}

func TestM959EffectiveRoutingCostHourQuotaSunkBeatsCold(t *testing.T) {
	cfg := []byte("{\"credit_cost_usd\":2,\"min_remaining_minutes\":5}")
	lease := &LeaseStats{Active: true, RemainingSec: 40 * 60, TaskCount: 3, WindowMinutes: 60}
	closeTo(t, EffectiveRoutingCost(1.5, true, CostModelHourQuota, cfg, lease), 0, 1e-12, "sunk hour cost")
	closeTo(t, EffectiveRoutingCost(1.5, true, CostModelHourQuota, cfg, nil), 2, 1e-12, "cold hour cost")
	if !(EffectiveRoutingCost(0, true, CostModelTokenQuota, nil, nil) < EffectiveRoutingCost(1.5, true, CostModelHourQuota, cfg, nil)) {
		t.Fatal("free token tier must beat a cold hour_quota tier")
	}
	closeTo(t, EffectiveRoutingCost(1.5, true, CostModelHourQuota, []byte("{}"), nil), 1.5, 1e-12, "hour fallback to stored cost")
	if got := EffectiveRoutingCost(0, false, CostModelHourQuota, []byte("{}"), nil); !math.IsInf(got, 1) {
		t.Fatalf("unknown cold hour cost = %v, want +Inf", got)
	}
	// M-1015: an unconfigured cold hour_quota tier (credit 0, stored cost 0)
	// must not route at 0 — 0 is reserved for a sunk open lease.
	if got := EffectiveRoutingCost(0, true, CostModelHourQuota, []byte("{}"), nil); got <= 0 {
		t.Fatalf("unconfigured cold hour cost = %v, want non-zero", got)
	}
	// Even inside a stale config with no credit, a positive stored cost stays
	// the cold proxy.
	closeTo(t, EffectiveRoutingCost(0.75, true, CostModelHourQuota, []byte("{\"credit_cost_usd\":0}"), nil), 0.75, 1e-12, "positive stored cost proxy")
}

func TestM959EffectiveRoutingCostTokenAndLocal(t *testing.T) {
	closeTo(t, EffectiveRoutingCost(0.25, true, CostModelTokenQuota, nil, nil), 0.25, 1e-12, "token stored cost")
	if got := EffectiveRoutingCost(0, false, CostModelTokenQuota, nil, nil); !math.IsInf(got, 1) {
		t.Fatalf("unknown token cost = %v, want +Inf", got)
	}
	closeTo(t, EffectiveRoutingCost(0.5, true, CostModelLocalPower, nil, nil), 0.5, 1e-12, "local stored cost")
	closeTo(t, EffectiveRoutingCost(0, false, CostModelLocalPower, []byte("{\"power_watts\":300,\"kwh_rate_usd\":0.15}"), nil), 0.045, 1e-9, "local energy proxy")
}

func TestM959SortTiersByEffectiveCost(t *testing.T) {
	created := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	mk := func(name string, cost string, model string, cfg string) db.ModelTier {
		return db.ModelTier{Name: name, Idx: 0, Provider: "p", Model: "m", Cost: mustNumeric(t, cost), CostModel: model, CostConfig: []byte(cfg), CreatedAt: pgtype.Timestamptz{Time: created, Valid: true}}
	}
	cold := mk("cold-hour", "1", CostModelHourQuota, "{\"credit_cost_usd\":5}")
	free := mk("free-token", "0", CostModelTokenQuota, "")
	local := mk("local", "0.10", CostModelLocalPower, "")
	tiers := []db.ModelTier{cold, local, free}
	idxOf := func(db.ModelTier) int32 { return 0 }
	costOf := func(tr db.ModelTier) float64 {
		f, _ := tr.Cost.Float64Value()
		return EffectiveRoutingCost(f.Float64, tr.Cost.Valid, tr.CostModel, tr.CostConfig, nil)
	}
	sortTiersByEffectiveCost(tiers, idxOf, costOf)
	if tiers[0].Name != "free-token" {
		t.Fatalf("first = %q, want free-token", tiers[0].Name)
	}
	if tiers[2].Name != "cold-hour" {
		t.Fatalf("last = %q, want cold-hour", tiers[2].Name)
	}
	lease := &LeaseStats{Active: true, RemainingSec: 30 * 60, WindowMinutes: 60}
	closeTo(t, EffectiveRoutingCost(1, true, CostModelHourQuota, cold.CostConfig, lease), 0, 1e-12, "sunk hour effective cost")
}

func TestM959ClampHourQuotaSlots(t *testing.T) {
	if slots, resume := ClampHourQuotaSlots(CostModelHourQuota, 5, 3); slots != 1 || resume != 0 {
		t.Fatalf("hour clamp = %d/%d, want 1/0", slots, resume)
	}
	if slots, resume := ClampHourQuotaSlots(CostModelTokenQuota, 5, 3); slots != 5 || resume != 3 {
		t.Fatalf("token passthrough = %d/%d, want 5/3", slots, resume)
	}
	if slots, resume := ClampHourQuotaSlots("", 5, 3); slots != 5 || resume != 3 {
		t.Fatalf("empty passthrough = %d/%d, want 5/3", slots, resume)
	}
}

func TestM959HostWattsFromTelemetry(t *testing.T) {
	got := HostWattsFromTelemetry([]byte("{\"power_watts\":850,\"load1\":0.5}"))
	if !got.Available || got.PowerWatts != 850 {
		t.Fatalf("telemetry watts = %+v, want 850 available", got)
	}
	if got := HostWattsFromTelemetry([]byte("{\"load1\":0.5}")); got.Available {
		t.Fatalf("no power key must report unavailable, got %+v", got)
	}
	if got := HostWattsFromTelemetry(nil); got.Available {
		t.Fatalf("empty telemetry must report unavailable, got %+v", got)
	}
}
