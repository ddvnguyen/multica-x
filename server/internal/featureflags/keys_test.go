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

// M-965 (S3): the four MMX module switches default on and can be turned off
// via FF_MMX_<KEY>=false. Off state is what makes routes 404 / UI hide /
// upstream dispatch; the helpers must report the flag value faithfully and
// default to on when unset (nil service or missing key).
func TestMmxModuleSwitchesDefaultOnAndCanBeDisabled(t *testing.T) {
	cases := []struct {
		name    string
		key     string
		enabled func(context.Context, *featureflag.Service) bool
	}{
		{"mmx_tiers", MmxTiers, MmxTiersEnabled},
		{"mmx_session_policy", MmxSessionPolicy, MmxSessionPolicyEnabled},
		{"mmx_ask_plan", MmxAskPlan, MmxAskPlanEnabled},
		{"mmx_decisions", MmxDecisions, MmxDecisionsEnabled},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			// nil service => default on.
			if !c.enabled(context.Background(), nil) {
				t.Fatalf("%s: nil service must default on", c.name)
			}
			provider := featureflag.NewStaticProvider()
			flags := featureflag.NewService(provider)
			// unset key => default on.
			if !c.enabled(context.Background(), flags) {
				t.Fatalf("%s: unset key must default on", c.name)
			}
			// explicitly off.
			provider.Set(c.key, featureflag.Rule{Default: false})
			if c.enabled(context.Background(), flags) {
				t.Fatalf("%s: explicitly off must report disabled", c.name)
			}
			// explicitly on.
			provider.Set(c.key, featureflag.Rule{Default: true})
			if !c.enabled(context.Background(), flags) {
				t.Fatalf("%s: explicitly on must report enabled", c.name)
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

// M-1062: mmx_threads defaults off during canary but must still be
// published to the frontend (clients fail closed on absence). With
// FF_MMX_THREADS=true it must publish true so the WorkPanel Threads
// row can render.
func TestMmxThreadsPublishedToFrontend(t *testing.T) {
	ctx := context.Background()

	// Unset (default): key present, value false.
	unset := featureflag.NewService(featureflag.NewStaticProvider())
	out := EvaluateFrontendPublicFlags(ctx, unset)
	if got, published := out[MmxThreads]; !published {
		t.Fatal("mmx_threads: must be published to frontend")
	} else if got {
		t.Fatal("mmx_threads: want false by default, got true")
	}

	// FF_MMX_THREADS=true: key present, value true.
	t.Setenv("FF_MMX_THREADS", "true")
	envFlags := featureflag.NewService(featureflag.NewEnvProvider("FF_"))
	out = EvaluateFrontendPublicFlags(ctx, envFlags)
	if got, published := out[MmxThreads]; !published {
		t.Fatal("mmx_threads: must be published to frontend when enabled")
	} else if !got {
		t.Fatal("mmx_threads: want true under FF_MMX_THREADS=true, got false")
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
