package middleware

import (
	"context"
	"errors"
	"net/http"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/attribution"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

type chainFactsGetter interface {
	GetDelegatedSubscriptionFacts(ctx context.Context, arg db.GetDelegatedSubscriptionFactsParams) (db.GetDelegatedSubscriptionFactsRow, error)
}

// PromptOptIn names the opt-in a trusted run is exercising, so HumanPrompted
// can require every agent it delegates through to hold the SAME one (M-752 R3).
type PromptOptIn int

const (
	// PromptOptInAdmin is allow_human_triggered_admin: the admin routes.
	PromptOptInAdmin PromptOptIn = iota
	// PromptOptInCrossWorkspace is allow_cross_workspace: acting in another
	// workspace.
	PromptOptInCrossWorkspace
)

// HumanPrompted reports whether a person's own action started the chain of
// runs this one belongs to. An originator alone does not say so: autopilot
// schedule, webhook and wakeup runs carry whoever armed them (MUL-6951), and
// every agent hop copies that person on. Only the label of the chain's first
// run tells them apart, and anything it cannot prove counts as not prompted.
//
// M-752 also requires every DELEGATOR in the lineage — every hop between this
// run and the chain root — to belong to an agent holding the same opt-in: a
// non-trusted run could otherwise @mention a trusted agent, let the copy of its
// own originator make that run look prompted, and write the trusted agent's
// instructions without editing anything. The opt-in of this run's own agent is
// checked by the caller before it reads anything here.
func (run TaskRun) HumanPrompted(ctx context.Context, q chainFactsGetter, optIn PromptOptIn) (bool, error) {
	if !run.OriginatorID.Valid || !run.TaskID.Valid || !run.BoundWorkspaceID.Valid {
		return false, nil
	}
	facts, err := q.GetDelegatedSubscriptionFacts(ctx, db.GetDelegatedSubscriptionFactsParams{
		OriginTaskID: run.TaskID,
		WorkspaceID:  run.BoundWorkspaceID,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	// agent_run and creator_fallback are terminal labels: a machine
	// credential enqueued that run, or no person acted on it (M-752 R1).
	if facts.RootSource.String != string(attribution.SourceDirectHuman) {
		return false, nil
	}
	delegatorsOptedIn := facts.DelegatorsAllAdmin
	if optIn == PromptOptInCrossWorkspace {
		delegatorsOptedIn = facts.DelegatorsAllCross
	}
	return delegatorsOptedIn, nil
}

// ResolveEnqueuedAttribution is the ONE write choke point every run's
// attribution passes through before it is stored (M-752).
//
// A run enqueued with a machine task credential — any request middleware
// authenticated with a task token — is relabelled agent_run, so the eight
// quick-create / chat / trigger / assign / rerun paths that used to stamp
// direct_human cannot make a run look like a person's own; whatever person
// the resolving rule found is kept, so authorization does not move. Without
// that credential, a direct_human result no person acted on is relabelled
// creator_fallback: the issue creator is still named, but the run is not
// prompted. Every other source is already terminal or precise and passes
// through unchanged.
func ResolveEnqueuedAttribution(ctx context.Context, attr attribution.Result) attribution.Result {
	if run, ok := TaskRunFromContext(ctx); ok {
		switch attr.Source {
		case attribution.SourceDirectHuman, attribution.SourceCreatorFallback:
			return attribution.AgentRun(attr, run.TaskID)
		}
		return attr
	}
	return attribution.CreatorFallback(attr)
}

// ProtectedAgent reports whether agent needs a person's own action — or a
// trusted agent run's — to change what it is told to do (M-752 R5). That is an
// agent with either trusted-automation opt-in on, or a Role that any such
// agent implements.
//
// Composition only runs one way: an Agent names a Role and inherits the Role's
// instructions and enabled skills (service/role_composition.go). Changing the
// Role therefore changes every agent that implements it, so a Role is protected
// by an opted-in implementer. An agent is NOT protected by the opt-in of the
// Role it implements — nothing it owns reaches the Role or the other
// implementers. One predicate, so the agent routes, the skill and squad routes
// and the wakeup join cannot drift apart.
func ProtectedAgent(ctx context.Context, q *db.Queries, agent db.Agent) (bool, error) {
	if agent.AllowHumanTriggeredAdmin || agent.AllowCrossWorkspace {
		return true, nil
	}
	if agent.Subtype != "role" {
		return false, nil
	}
	protected, err := q.RoleHasOptedInImplementer(ctx, db.RoleHasOptedInImplementerParams{
		RoleID:      agent.ID,
		WorkspaceID: agent.WorkspaceID,
	})
	if err != nil {
		return false, err
	}
	return protected, nil
}

// mayCrossWorkspace is the part of the cross-workspace opt-in that needs no
// query. authorizeWorkspaceTarget checks the rest.
func (run TaskRun) mayCrossWorkspace() bool {
	return run.AllowCrossWorkspace && run.OriginatorID.Valid
}

// retargetTaskRun lets a URL parameter name the target of a request that sent
// no workspace selector, for a run that may act there. It moves X-Workspace-ID
// onto it and returns its canonical ID; otherwise it writes the refusal.
func retargetTaskRun(w http.ResponseWriter, r *http.Request, queries *db.Queries, workspaceID string) (string, bool) {
	run, ok := TaskRunFromContext(r.Context())
	target, err := util.ParseUUID(workspaceID)
	if !ok || err != nil || run.explicitWorkspace || r.Header.Get("X-Workspace-ID") != util.UUIDToString(run.BoundWorkspaceID) {
		writeError(w, http.StatusForbidden, errTaskTokenWorkspaceMismatch)
		return "", false
	}
	if target != run.BoundWorkspaceID && !authorizeWorkspaceTarget(w, r, queries, run, target) {
		return "", false
	}
	selected := util.UUIDToString(target)
	r.Header.Set("X-Workspace-ID", selected)
	return selected, true
}

// authorizeWorkspaceTarget checks that run may act in target, a workspace
// other than the one its token was issued for: the agent opted in, a person
// prompted the run, and every person behind it is a member of target. It
// writes the refusal and returns false otherwise.
func authorizeWorkspaceTarget(w http.ResponseWriter, r *http.Request, queries *db.Queries, run TaskRun, target pgtype.UUID) bool {
	if !run.mayCrossWorkspace() {
		writeError(w, http.StatusForbidden, errTaskTokenWorkspaceMismatch)
		return false
	}
	prompted, err := run.HumanPrompted(r.Context(), queries, PromptOptInCrossWorkspace)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to resolve access")
		return false
	}
	if !prompted {
		writeError(w, http.StatusForbidden, errTaskTokenWorkspaceMismatch)
		return false
	}
	member, err := queries.GetMemberByUserAndWorkspace(r.Context(), db.GetMemberByUserAndWorkspaceParams{
		UserID: run.RuntimeOwnerID, WorkspaceID: target,
	})
	if err == nil {
		_, err = run.CapRole(r.Context(), queries, member)
	}
	if errors.Is(err, pgx.ErrNoRows) || errors.Is(err, ErrTaskRunPersonNotMember) {
		writeError(w, http.StatusForbidden, ErrTaskRunPersonNotMember.Error())
		return false
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to resolve workspace role")
		return false
	}
	return true
}
