package featureflags

import (
	"context"
	"testing"

	"github.com/multica-ai/multica/server/pkg/featureflag"
)

// The Role subtype is a workspace-targetable, default-off flag: the helper
// must attach the workspace to the evaluation context so an allow_by rule can
// enable it on lane z alone, and fail closed when no workspace is known.
func TestAgentRoleTypeEnabledForWorkspace(t *testing.T) {
	provider := featureflag.NewStaticProvider()
	provider.Set(AgentRoleType, featureflag.Rule{
		Default: false,
		AllowBy: "workspace_id",
		Allow:   []string{"lane-z-workspace"},
	})
	flags := featureflag.NewService(provider)
	ctx := context.Background()

	if !AgentRoleTypeEnabledForWorkspace(ctx, flags, "lane-z-workspace") {
		t.Fatal("targeted workspace must see the Role flag enabled")
	}
	if AgentRoleTypeEnabledForWorkspace(ctx, flags, "other-workspace") {
		t.Fatal("untargeted workspace must see the Role flag disabled")
	}
	if AgentRoleTypeEnabledForWorkspace(ctx, flags, "") {
		t.Fatal("empty workspace id must fail closed")
	}
	if AgentRoleTypeEnabledForWorkspace(ctx, nil, "lane-z-workspace") {
		t.Fatal("nil flag service must fail closed")
	}
}

// M-965 (S3) / M-1313: all 10 MMX module switches default on when unset and
// can be individually turned off via FF_MMX_<KEY>=false. The 5 flags flipped
// in M-1313 keep nil-service -> false for test/harness compatibility.
func TestMmxModuleSwitchesDefaultOnAndCanBeDisabled(t *testing.T) {
	cases := []struct {
		name      string
		key       string
		envVar    string
		nilOn     bool
		published bool
		enabled   func(context.Context, *featureflag.Service) bool
	}{
		{"mmx_tiers", MmxTiers, "FF_MMX_TIERS", true, true, MmxTiersEnabled},
		{"mmx_session_policy", MmxSessionPolicy, "FF_MMX_SESSION_POLICY", true, true, MmxSessionPolicyEnabled},
		{"mmx_ask_plan", MmxAskPlan, "FF_MMX_ASK_PLAN", true, true, MmxAskPlanEnabled},
		{"mmx_decisions", MmxDecisions, "FF_MMX_DECISIONS", true, true, MmxDecisionsEnabled},
		{"mmx_shared_config", MmxSharedConfig, "FF_MMX_SHARED_CONFIG", true, true, MmxSharedConfigEnabled},
		{"mmx_context_summary", MmxContextSummary, "FF_MMX_CONTEXT_SUMMARY", false, false, MmxContextSummaryEnabled},
		{"mmx_skill_tiered_loading", MmxSkillTieredLoading, "FF_MMX_SKILL_TIERED_LOADING", false, false, MmxSkillTieredLoadingEnabled},
		{"mmx_threads", MmxThreads, "FF_MMX_THREADS", false, true, MmxThreadsEnabled},
		{"mmx_run_scoring", MmxRunScoring, "FF_MMX_RUN_SCORING", false, false, MmxRunScoringEnabled},
		{"mmx_orchestrator_wake", MmxOrchestratorWake, "FF_MMX_ORCHESTRATOR_WAKE", false, false, MmxOrchestratorWakeEnabled},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := c.enabled(context.Background(), nil); got != c.nilOn {
				t.Fatalf("%s: nil service = %v, want %v", c.name, got, c.nilOn)
			}
			provider := featureflag.NewStaticProvider()
			flags := featureflag.NewService(provider)
			// unset key => default on.
			if !c.enabled(context.Background(), flags) {
				t.Fatalf("%s: unset key must default on", c.name)
			}
			// explicitly off via rule.
			provider.Set(c.key, featureflag.Rule{Default: false})
			if c.enabled(context.Background(), flags) {
				t.Fatalf("%s: explicitly off must report disabled", c.name)
			}
			// explicitly on via rule.
			provider.Set(c.key, featureflag.Rule{Default: true})
			if !c.enabled(context.Background(), flags) {
				t.Fatalf("%s: explicitly on must report enabled", c.name)
			}
			// kill-switch via FF_MMX_<KEY>=false env override.
			t.Setenv(c.envVar, "false")
			envFlags := featureflag.NewService(featureflag.NewEnvProvider(featureflag.EnvOverridePrefix))
			if c.enabled(context.Background(), envFlags) {
				t.Fatalf("%s: %s=false must disable flag", c.name, c.envVar)
			}

			if !c.published {
				return
			}
			// The frontend-published map must carry the same verdict:
			// unset publishes true (default on), explicit off publishes
			// false. Regression guard for the fail-closed loop default.
			pubProvider := featureflag.NewStaticProvider()
			pubFlags := featureflag.NewService(pubProvider)
			if got := EvaluateFrontendPublicFlags(context.Background(), pubFlags)[c.key]; !got {
				t.Fatalf("%s: unset key must publish true to frontend", c.name)
			}
			pubProvider.Set(c.key, featureflag.Rule{Default: false})
			if got := EvaluateFrontendPublicFlags(context.Background(), pubFlags)[c.key]; got {
				t.Fatalf("%s: explicitly off must publish false to frontend", c.name)
			}
		})
	}
}

// M-1062 / M-1313: mmx_threads defaults on and is published to the frontend;
// FF_MMX_THREADS=false disables it cleanly.
func TestMmxThreadsPublishedToFrontend(t *testing.T) {
	ctx := context.Background()

	// Unset (default): key present, value true.
	unset := featureflag.NewService(featureflag.NewStaticProvider())
	out := EvaluateFrontendPublicFlags(ctx, unset)
	if got, published := out[MmxThreads]; !published {
		t.Fatal("mmx_threads: must be published to frontend")
	} else if !got {
		t.Fatal("mmx_threads: want true by default, got false")
	}

	// FF_MMX_THREADS=false: key present, value false.
	t.Setenv("FF_MMX_THREADS", "false")
	envFlags := featureflag.NewService(featureflag.NewEnvProvider("FF_"))
	out = EvaluateFrontendPublicFlags(ctx, envFlags)
	if got, published := out[MmxThreads]; !published {
		t.Fatal("mmx_threads: must be published to frontend when disabled")
	} else if got {
		t.Fatal("mmx_threads: want false under FF_MMX_THREADS=false, got true")
	}
}

func TestMulticaV1WorkspaceTargeting(t *testing.T) {
	provider := featureflag.NewStaticProvider()
	provider.Set(MulticaV1, featureflag.Rule{
		Default: false,
		AllowBy: "workspace_id",
		Allow:   []string{"ws-dogfood"},
	})
	svc := featureflag.NewService(provider)

	dogfoodCtx := featureflag.WithEvalContext(context.Background(), featureflag.EvalContext{
		WorkspaceID: "ws-dogfood",
	})
	externalCtx := featureflag.WithEvalContext(context.Background(), featureflag.EvalContext{
		WorkspaceID: "ws-external",
	})

	if !MulticaV1Enabled(dogfoodCtx, svc) {
		t.Fatal("expected multica_v1 enabled for allowlisted workspace")
	}
	if MulticaV1Enabled(externalCtx, svc) {
		t.Fatal("expected multica_v1 disabled for non-allowlisted workspace")
	}
	if MulticaV1Enabled(context.Background(), svc) {
		t.Fatal("expected multica_v1 disabled when eval context is absent")
	}

	dogfoodFlags := EvaluateWorkspaceFlags(dogfoodCtx, svc)
	if !dogfoodFlags[MulticaV1] {
		t.Fatalf("EvaluateWorkspaceFlags(dogfood) = %+v, want true", dogfoodFlags)
	}
	externalFlags := EvaluateWorkspaceFlags(externalCtx, svc)
	if externalFlags[MulticaV1] {
		t.Fatalf("EvaluateWorkspaceFlags(external) = %+v, want false", externalFlags)
	}
}

func TestMulticaV1EnvOverride(t *testing.T) {
	t.Setenv("FF_MULTICA_V1", "true")
	svc := featureflag.NewService(featureflag.NewEnvProvider(featureflag.EnvOverridePrefix))
	if !MulticaV1Enabled(context.Background(), svc) {
		t.Fatal("expected FF_MULTICA_V1=true to enable multica_v1")
	}
}
