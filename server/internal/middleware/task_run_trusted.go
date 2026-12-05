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

// HumanPrompted reports whether a person's own action started the chain of
// runs this one belongs to. An originator alone does not say so: autopilot
// schedule, webhook and wakeup runs carry whoever armed them (MUL-6951), and
// every agent hop copies that person on. Only the label of the chain's first
// run tells them apart, and anything it cannot prove counts as not prompted.
func (run TaskRun) HumanPrompted(ctx context.Context, q chainFactsGetter) (bool, error) {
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
	return facts.RootSource.String == string(attribution.SourceDirectHuman), nil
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
	prompted, err := run.HumanPrompted(r.Context(), queries)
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
