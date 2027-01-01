package featureflags

import (
	"context"

	"github.com/multica-ai/multica/server/pkg/featureflag"
)

// MMX module switches (M-965, S3; M-1313). Default on; each flag can be
// individually disabled with FF_MMX_<KEY>=false. Seam-extracted from keys.go
// so the upstream file carries only its own flags.

const (
	// AgentRoleType gates the additive agent subtype (`agent` | `role`) and the
	// implements_role_id / tier_role fields on the agent API (M-499 slice 1).
	// Off by default: enable it for a single workspace with an allow rule keyed
	// on workspace_id. Existing Agents and their direct/use_tiers flows never
	// read this flag.
	AgentRoleType = "agent_role_type"
	// MmxTiers gates the MMX tier picker / model-tier routing surface
	// (mmx_tiers, incl. auto-tier). Default on.
	MmxTiers = "mmx_tiers"
	// MmxSessionPolicy gates the MMX session policy surface. Default on.
	MmxSessionPolicy = "mmx_session_policy"
	// MmxAskPlan gates the MMX ask/plan (native question card + plan) surface.
	// Default on.
	MmxAskPlan = "mmx_ask_plan"
	// MmxDecisions gates the MMX decisions (issue decision record/response)
	// surface. Default on.
	MmxDecisions = "mmx_decisions"
	// MmxContextSummary gates the MMX context summary (two-layer Postgres
	// digest) surface. Default on (M-1313); kill-switch via
	// FF_MMX_CONTEXT_SUMMARY=false.
	MmxContextSummary = "mmx_context_summary"
	// MmxSkillTieredLoading gates the MMX skill tiered loading surface
	// (preload/deferred skill split). Default on (M-1313); kill-switch via
	// FF_MMX_SKILL_TIERED_LOADING=false.
	MmxSkillTieredLoading = "mmx_skill_tiered_loading"
	// MmxThreads gates the MMX issue-backed Threads surface (per-project
	// and workspace threads, M-1062 Phase 4A). Default on (M-1313);
	// kill-switch via FF_MMX_THREADS=false.
	// Note: the server-side trigger gate for existing thread backing
	// issues stays enforced even when this flag is off (see threads_mmx.go).
	MmxThreads = "mmx_threads"
	// MmxSharedConfig gates sharing custom runtimes across workspaces on one
	// machine (M-1135 S1). Default on.
	MmxSharedConfig = "mmx_shared_config"
	// MmxRunScoring gates the MMX per-run telemetry & scoring surface
	// (mmx_task_intake + mmx_run_score, M-1240). Default on (M-1313);
	// kill-switch via FF_MMX_RUN_SCORING=false.
	MmxRunScoring = "mmx_run_scoring"
	// MmxOrchestratorWake gates the batched Orchestrator wake tool surface
	// (M-1208). Default on (M-1313); kill-switch via
	// FF_MMX_ORCHESTRATOR_WAKE=false.
	MmxOrchestratorWake = "mmx_orchestrator_wake"
	// MmxOtelExport gates the MMX daemon's OpenTelemetry/Phoenix trace export
	// (M-1257). Default OFF; export additionally requires MULTICA_OTEL_ENDPOINT.
	MmxOtelExport = "mmx_otel_export"
)

func MmxTiersEnabled(ctx context.Context, flags *featureflag.Service) bool {
	if flags == nil {
		return true
	}
	return flags.IsEnabled(ctx, MmxTiers, true)
}

func MmxSessionPolicyEnabled(ctx context.Context, flags *featureflag.Service) bool {
	if flags == nil {
		return true
	}
	return flags.IsEnabled(ctx, MmxSessionPolicy, true)
}

func MmxAskPlanEnabled(ctx context.Context, flags *featureflag.Service) bool {
	if flags == nil {
		return true
	}
	return flags.IsEnabled(ctx, MmxAskPlan, true)
}

func MmxDecisionsEnabled(ctx context.Context, flags *featureflag.Service) bool {
	if flags == nil {
		return true
	}
	return flags.IsEnabled(ctx, MmxDecisions, true)
}

func MmxContextSummaryEnabled(ctx context.Context, flags *featureflag.Service) bool {
	if flags == nil {
		return false
	}
	return flags.IsEnabled(ctx, MmxContextSummary, true)
}

// MmxThreadsEnabled gates the MMX issue-backed Threads surface.
// Default on (M-1313); nil flag service stays false for harness compatibility.
func MmxThreadsEnabled(ctx context.Context, flags *featureflag.Service) bool {
	if flags == nil {
		return false
	}
	return flags.IsEnabled(ctx, MmxThreads, true)
}

// MmxRunScoringEnabled gates the MMX per-run telemetry & scoring surface.
// Default on (M-1313); nil flag service stays false for harness compatibility.
func MmxRunScoringEnabled(ctx context.Context, flags *featureflag.Service) bool {
	if flags == nil {
		return false
	}
	return flags.IsEnabled(ctx, MmxRunScoring, true)
}

// MmxSkillTieredLoadingEnabled gates the MMX skill tiered loading surface.
// Default on (M-1313); nil flag service stays false for harness compatibility.
func MmxSkillTieredLoadingEnabled(ctx context.Context, flags *featureflag.Service) bool {
	if flags == nil {
		return false
	}
	return flags.IsEnabled(ctx, MmxSkillTieredLoading, true)
}

func MmxSharedConfigEnabled(ctx context.Context, flags *featureflag.Service) bool {
	if flags == nil {
		return true
	}
	return flags.IsEnabled(ctx, MmxSharedConfig, true)
}

// MmxOrchestratorWakeEnabled gates the batched Orchestrator wake tool surface.
// Default on (M-1313); nil flag service stays false for harness compatibility.
func MmxOrchestratorWakeEnabled(ctx context.Context, flags *featureflag.Service) bool {
	if flags == nil {
		return false
	}
	return flags.IsEnabled(ctx, MmxOrchestratorWake, true)
}

// AgentRoleTypeEnabledForWorkspace evaluates AgentRoleType with the workspace
// attached to the flag context, so `allow_by: workspace_id` rules can enable
// the Role subtype for one workspace (lane z) while the default stays off.
// An empty workspace id fails closed.
func AgentRoleTypeEnabledForWorkspace(ctx context.Context, flags *featureflag.Service, workspaceID string) bool {
	if workspaceID == "" || flags == nil {
		return false
	}
	scoped := featureflag.WithEvalContext(ctx, featureflag.EvalContext{WorkspaceID: workspaceID})
	return flags.IsEnabled(scoped, AgentRoleType, false)
}
