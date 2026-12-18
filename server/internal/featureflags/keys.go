package featureflags

import (
	"context"

	"github.com/multica-ai/multica/server/pkg/featureflag"
)

const (
	// BillingWorkspaceSubscriptions gates the workspace-scoped entitlement,
	// Stripe Checkout, seat reconcile, and Billing Portal proxy surface. It is
	// deliberately off by default so the main repository can ship before the
	// managed cloud enables its matching billing.subscriptions capability.
	BillingWorkspaceSubscriptions = "billing_workspace_subscriptions"
	// ComposioMCPApps gates the Composio app management UI and — together with
	// the MUL-3963 permission_mode / invocation_targets access model it depends
	// on — the aligned Private / Public-to picker in the agent create flow.
	// The access model exists to gate Composio sharing, so the two ship on the
	// same switch.
	ComposioMCPApps = "composio_mcp_apps"
	// PluginsV1 gates the user-facing Plugin catalog and lifecycle management
	// APIs while the first product slice is dogfooded. It deliberately does not
	// gate pinned Task/Run execution: disabling discovery and management must not
	// mutate an immutable execution manifest that is already in flight.
	PluginsV1 = "plugins_v1"
	// LocalSearchIndex gates the sync endpoints behind Web/Desktop local search
	// (MUL-7754). On by default. Turning it off (FF_LOCAL_SEARCH_INDEX=off)
	// makes those endpoints answer 404, so clients stop syncing and search
	// through the server again without a client release.
	LocalSearchIndex = "local_search_index"
	// IssueDescriptionLive lets people and agents edit an issue's description
	// together in real time (MUL-9778), on the collaboration service Docs use.
	// Off by default; FF_ISSUE_DESCRIPTION_LIVE=true turns it on where that
	// service is configured. It is a GLOBAL switch. Turning it off sends
	// editors back to saving through the API; sessions already open still
	// save what was typed.
	IssueDescriptionLive = "issue_description_live"
	// DashboardHistory365d offers the 365-day range on the workspace dashboard
	// (MUL-9490). On by default; FF_DASHBOARD_HISTORY_365D=off hides the range
	// again if the year-long dashboard queries turn out too slow for a
	// deployment. It only hides the range in the client; the plan's history
	// limit is enforced on the server either way. Clients treat a missing key
	// as off, so a newer client never offers 365 days to a server that would
	// read days=371 as the default 30.
	DashboardHistory365d = "dashboard_history_365d"
	// agentBuilderCompat is no longer a release flag. Keep publishing the key
	// as enabled so installed desktop clients that still gate the AI creation
	// entry on this config decision receive the permanently enabled behavior.
	agentBuilderCompat = "agents_agent_builder"
	// agentSkillTogglesCompat is no longer a release flag. Keep publishing the
	// key as enabled so installed v0.4.0 desktop clients, which still gate the
	// switch on this config decision, receive the permanently enabled behavior.
	agentSkillTogglesCompat = "agents_skill_toggles"
	// resourceLabelsCompat is no longer a release flag. Keep publishing the key
	// as enabled for installed desktop clients from v0.4.0 through at least
	// v0.4.15, every release shipped before this change. Unlike the skill-toggle
	// gate above, which was removed client-side in v0.4.1, the resource-label
	// gate remained in every such client and fails closed (default false) if
	// the key stops being published.
	resourceLabelsCompat = "settings_resource_labels"
	// projectWorkflowsCompat keeps workflow UI available in installed desktop
	// clients that still gate it on this config decision and default to false.
	projectWorkflowsCompat = "project_workflows_v1"
	// docsCompat is no longer a release flag: Docs launched for everyone.
	// Keep publishing the key as enabled so installed desktop clients, which
	// gate the Docs space on this config decision and default to false, show
	// it too.
	docsCompat = "docs_v1"
	// AgentRoleType gates the additive agent subtype (`agent` | `role`) and the
	// implements_role_id / tier_role fields on the agent API (M-499 slice 1).
	// Off by default: enable it for a single workspace with an allow rule keyed
	// on workspace_id. Existing Agents and their direct/use_tiers flows never
	// read this flag.
	AgentRoleType = "agent_role_type"
	// MmxTiers gates the MMX tier picker / model-tier routing surface
	// (mmx_tiers, incl. auto-tier). Default on. Off = tier routes 404, tier
	// pickers hidden in the UI, and dispatch falls back to upstream
	// (no tier-based routing). Data/schema untouched.
	MmxTiers = "mmx_tiers"
	// MmxSessionPolicy gates the MMX session policy surface. Default on.
	// Off = session-policy routes 404, UI hidden, upstream dispatch.
	MmxSessionPolicy = "mmx_session_policy"
	// MmxAskPlan gates the MMX ask/plan (native question card + plan) surface.
	// Default on. Off = ask/plan routes 404, UI hidden, upstream dispatch.
	MmxAskPlan = "mmx_ask_plan"
	// MmxDecisions gates the MMX decisions (issue decision record/response)
	// surface. Default on. Off = decision routes 404, UI hidden, upstream
	// dispatch.
	MmxDecisions = "mmx_decisions"
)

var frontendPublicFlags = []string{
	BillingWorkspaceSubscriptions,
	ComposioMCPApps,
	PluginsV1,
	// Published so Team/Role UI can gate on it; lane-only until the
	// FF_AGENT_ROLE_TYPE env override is set elsewhere. Off by default.
	AgentRoleType,
	// MMX module switches (M-965, S3). Default on; published so the frontend
	// can hide MMX surfaces when an operator turns a flag off
	// (FF_MMX_<KEY>=false). Off = routes 404 + UI hidden + upstream dispatch.
	MmxTiers,
	MmxSessionPolicy,
	MmxAskPlan,
	MmxDecisions,
}

func BillingWorkspaceSubscriptionsEnabled(ctx context.Context, flags *featureflag.Service) bool {
	return flags.IsEnabled(ctx, BillingWorkspaceSubscriptions, false)
}

func ComposioMCPAppsEnabled(ctx context.Context, flags *featureflag.Service) bool {
	return flags.IsEnabled(ctx, ComposioMCPApps, false)
}

func PluginsV1Enabled(ctx context.Context, flags *featureflag.Service) bool {
	return flags.IsEnabled(ctx, PluginsV1, false)
}

func LocalSearchIndexEnabled(ctx context.Context, flags *featureflag.Service) bool {
	return flags.IsEnabled(ctx, LocalSearchIndex, true)
}

func IssueDescriptionLiveEnabled(ctx context.Context, flags *featureflag.Service) bool {
	return flags.IsEnabled(ctx, IssueDescriptionLive, false)
}

func DashboardHistory365dEnabled(ctx context.Context, flags *featureflag.Service) bool {
	return flags.IsEnabled(ctx, DashboardHistory365d, true)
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

// MMX module switches (M-965, S3). Default on. These are simple global
// switches (no workspace targeting) matching the upstream featureflag
// convention: an operator turns a module off with FF_MMX_<KEY>=false, which
// makes the corresponding routes 404, hides the UI, and falls back to
// upstream dispatch. Data/schema are untouched.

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

func EvaluateFrontendPublicFlags(ctx context.Context, flags *featureflag.Service) map[string]bool {
	out := make(map[string]bool, len(frontendPublicFlags)+6)
	for _, key := range frontendPublicFlags {
		out[key] = flags.IsEnabled(ctx, key, false)
	}
	out[DashboardHistory365d] = DashboardHistory365dEnabled(ctx, flags)
	// MMX module switches default on (M-965, S3): publish the helper
	// verdict, not the loop's fail-closed default, so an unset flag
	// reads as enabled in the frontend instead of hiding every MMX
	// surface on a stock deployment.
	out[MmxTiers] = MmxTiersEnabled(ctx, flags)
	out[MmxSessionPolicy] = MmxSessionPolicyEnabled(ctx, flags)
	out[MmxAskPlan] = MmxAskPlanEnabled(ctx, flags)
	out[MmxDecisions] = MmxDecisionsEnabled(ctx, flags)
	out[agentBuilderCompat] = true
	out[agentSkillTogglesCompat] = true
	out[resourceLabelsCompat] = true
	out[projectWorkflowsCompat] = true
	out[docsCompat] = true
	return out
}
