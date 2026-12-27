package handler

import (
	"github.com/multica-ai/multica/server/internal/moct"
	"github.com/multica-ai/multica/server/internal/service"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// applyClaimMemoryScopeMMX stamps the fork's per-claim memory settings. It runs
// only when the workspace row was read: an absent MoctMemoryInject means "keep
// injecting" to the daemon, so a failed lookup never makes memory disappear.
func applyClaimMemoryScopeMMX(resp *AgentTaskResponse, ws db.Workspace, composition service.RoleComposition) {
	// MOCT pre-run memory switch (S2-C, M-123), read on every claim so an
	// admin's change lands on the next run.
	inject := moctInjectEnabled(ws)
	resp.MoctMemoryInject = &inject
	resp.ContextComposerDelta = contextComposerDeltaEnabled(ws)
	// M-542: a run of an Agent that implements a Role also reads the Role's
	// knowledge scope. Writes stay attributed to the run's own Agent.
	if composition.Active() {
		readExpert := moct.ExpertRef(uuidToString(composition.RoleID))
		resp.MoctReadExpertID = &readExpert
	}
}
