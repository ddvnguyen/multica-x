package handler

// M-959 (S4): cost_model/cost_config validation and the hour_quota
// provider_slots clamp in normalizeTierInput (pure, no database).

import (
	"encoding/json"
	"testing"

	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

func TestM959NormalizeTierInputCostModel(t *testing.T) {
	str := func(s string) *string { return &s }
	intp := func(n int) *int { return &n }
	base := func() modelTierInput {
		return modelTierInput{Name: str("t-cost"), Provider: str("freebuff"), Model: str("m")}
	}

	params, _, err := normalizeTierInput(base(), nil, true)
	if err != nil {
		t.Fatalf("create err = %v", err)
	}
	if !params.CostModel.Valid || params.CostModel.String != "token_quota" {
		t.Fatalf("create cost_model = %+v, want token_quota", params.CostModel)
	}
	if string(params.CostConfig) != "{}" {
		t.Fatalf("create cost_config = %q, want {}", params.CostConfig)
	}

	in := base()
	in.CostModel = str("hour_quota")
	in.CostConfig = json.RawMessage("{\"credit_cost_usd\":1.5,\"session_window_minutes\":60}")
	in.CostConfigSet = true
	in.ProviderSlots = intp(5)
	params, _, err = normalizeTierInput(in, nil, true)
	if err != nil {
		t.Fatalf("hour create err = %v", err)
	}
	if params.CostModel.String != "hour_quota" {
		t.Fatalf("cost_model = %q, want hour_quota", params.CostModel.String)
	}
	if params.ProviderSlots != 1 {
		t.Fatalf("hour provider_slots = %d, want clamped 1", params.ProviderSlots)
	}
	var cfg map[string]float64
	if err := json.Unmarshal(params.CostConfig, &cfg); err != nil || cfg["credit_cost_usd"] != 1.5 {
		t.Fatalf("cost_config round-trip = %s err=%v", params.CostConfig, err)
	}

	bad := base()
	bad.CostModel = str("hourly")
	if _, _, err := normalizeTierInput(bad, nil, true); err == nil {
		t.Error("invalid cost_model should be rejected")
	}
	bad = base()
	bad.CostConfig = json.RawMessage("[1,2]")
	bad.CostConfigSet = true
	if _, _, err := normalizeTierInput(bad, nil, true); err == nil {
		t.Error("non-object cost_config should be rejected")
	}
	bad = base()
	bad.CostConfig = json.RawMessage("{\"credit_cost_usd\":-1}")
	bad.CostConfigSet = true
	if _, _, err := normalizeTierInput(bad, nil, true); err == nil {
		t.Error("negative cost_config value should be rejected")
	}
}

func TestM959NormalizeTierInputCostUpdateKeepsOmitted(t *testing.T) {
	falsep := func() *bool { b := false; return &b }
	cur := &db.ModelTier{Name: "t", Provider: "p", Model: "m", ProviderSlots: 2, Enabled: true, CostModel: "local_power", CostConfig: []byte("{\"power_watts\":400}")}
	in := modelTierInput{Enabled: falsep()}
	params, _, err := normalizeTierInput(in, cur, false)
	if err != nil {
		t.Fatalf("update err = %v", err)
	}
	if params.CostModel.String != "local_power" {
		t.Fatalf("kept cost_model = %q, want local_power", params.CostModel.String)
	}
	if string(params.CostConfig) != "{\"power_watts\":400}" {
		t.Fatalf("kept cost_config = %q", params.CostConfig)
	}
}
