package featureflags

import (
	"context"
	"testing"
	"time"

	"github.com/multica-ai/multica/server/pkg/featureflag"
)

func TestMmxOverrideProviderPrecedence(t *testing.T) {
	ctx := context.Background()
	base := featureflag.NewService(featureflag.NewEnvProvider("FF_"))
	svc, ov := WrapServiceWithMmxOverrides(base)

	// 1. Default ON when neither env nor DB override is set.
	if !svc.IsEnabled(ctx, MmxThreads, true) {
		t.Fatal("expected mmx_threads to default ON")
	}

	// 2. DB override OFF takes effect immediately.
	ov.Set(MmxOverrideRecord{
		FlagKey:   MmxThreads,
		Enabled:   false,
		UpdatedBy: "owner-1",
		UpdatedAt: time.Now().UTC(),
	})
	d := svc.Decision(ctx, MmxThreads, true)
	if d.Enabled || d.Source != "db_override" {
		t.Fatalf("expected db_override false, got enabled=%v source=%q", d.Enabled, d.Source)
	}

	// 3. Env=true does NOT override an explicit DB override OFF.
	t.Setenv("FF_MMX_THREADS", "true")
	if svc.IsEnabled(ctx, MmxThreads, true) {
		t.Fatal("expected DB override OFF to remain effective when env is true")
	}

	// 4. Env kill-switch (false) ALWAYS forces OFF even when DB override is ON.
	ov.Set(MmxOverrideRecord{FlagKey: MmxThreads, Enabled: true})
	t.Setenv("FF_MMX_THREADS", "false")
	d = svc.Decision(ctx, MmxThreads, true)
	if d.Enabled || d.Source != "env_kill_switch" {
		t.Fatalf("expected env_kill_switch false, got enabled=%v source=%q", d.Enabled, d.Source)
	}

	// 5. Clearing DB override restores default once env kill-switch is gone.
	t.Setenv("FF_MMX_THREADS", "true")
	ov.Delete(MmxThreads)
	if !svc.IsEnabled(ctx, MmxThreads, true) {
		t.Fatal("expected mmx_threads ON after clearing override")
	}
}

func TestBuildMmxFlagStatesIncludesAllTenFlags(t *testing.T) {
	ctx := context.Background()
	svc, ov := WrapServiceWithMmxOverrides(featureflag.NewService(featureflag.NewStaticProvider()))
	ov.Set(MmxOverrideRecord{FlagKey: MmxAskPlan, Enabled: false, UpdatedBy: "u1"})
	t.Setenv("FF_MMX_RUN_SCORING", "false")

	states := BuildMmxFlagStates(ctx, svc)
	if len(states) != 10 {
		t.Fatalf("expected 10 mmx_* flags, got %d", len(states))
	}

	byKey := make(map[string]MmxFlagState, len(states))
	for _, s := range states {
		byKey[s.Key] = s
	}

	ask := byKey[MmxAskPlan]
	if ask.DBOverride == nil || *ask.DBOverride != false || ask.EffectiveEnabled || ask.Source != "db_override" {
		t.Fatalf("unexpected mmx_ask_plan state: %+v", ask)
	}

	scoring := byKey[MmxRunScoring]
	if !scoring.EnvKillSwitch || scoring.EffectiveEnabled || scoring.Source != "env_kill_switch" {
		t.Fatalf("unexpected mmx_run_scoring state: %+v", scoring)
	}

	tiers := byKey[MmxTiers]
	if tiers.DBOverride != nil || !tiers.EffectiveEnabled || !tiers.DefaultEnabled {
		t.Fatalf("unexpected mmx_tiers state: %+v", tiers)
	}
}

func TestUnwrapMmxOverrideProvider(t *testing.T) {
	svc, ov := WrapServiceWithMmxOverrides(featureflag.NewService(featureflag.NewStaticProvider()))
	if got := UnwrapMmxOverrideProvider(svc); got != ov {
		t.Fatalf("expected unwrap to return exact override provider")
	}
	if got := UnwrapMmxOverrideProvider(nil); got != nil {
		t.Fatalf("expected nil for nil service")
	}
}
