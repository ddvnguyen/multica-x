package handler

import (
	"strings"

	"github.com/multica-ai/multica/server/internal/moct"
	"github.com/multica-ai/multica/server/internal/service"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// mmxClaimAgentRoleEnv is the daemon-internal CustomEnv key carrying the
// resolved agent role on claim payloads without modifying upstream claim
// structs. The daemon's isBlockedEnvKey strips all MULTICA_* keys before
// launching child agent processes.
const mmxClaimAgentRoleEnv = "MULTICA_AGENT_ROLE"

func mmxStampClaimAgentRole(a *TaskAgentData, role string) {
	if a == nil {
		return
	}
	role = strings.TrimSpace(role)
	if role == "" {
		return
	}
	if a.CustomEnv != nil && strings.TrimSpace(a.CustomEnv[mmxClaimAgentRoleEnv]) != "" {
		return
	}
	if a.CustomEnv == nil {
		a.CustomEnv = map[string]string{}
	}
	a.CustomEnv[mmxClaimAgentRoleEnv] = role
}

func mmxApplyClaimAgentRole(a *TaskAgentData, agent db.Agent) {
	switch {
	case agent.Role.Valid && strings.TrimSpace(agent.Role.String) != "":
		mmxStampClaimAgentRole(a, agent.Role.String)
	case agent.TierRole.Valid && strings.TrimSpace(agent.TierRole.String) != "":
		mmxStampClaimAgentRole(a, agent.TierRole.String)
	}
}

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
		mmxStampClaimAgentRole(resp.Agent, composition.RoleName)
	}
}
