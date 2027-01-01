package service

import (
	"context"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/dispatch"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// AgentReadinessBatch evaluates AgentReadiness for multiple agents using a
// single batched RuntimeLookup.GetMany query for all non-archived,
// runtime-bound agents. Verdicts are keyed by canonical agent UUID string.
//
// Archived and unbound-runtime checks are evaluated before the runtime query
// so those verdicts are always populated even if GetMany fails. For
// runtime-bound agents, if GetMany returns an error or omits a runtime row,
// that agent is absent from the returned map — mirroring single-agent
// AgentReadiness returning err != nil.
func AgentReadinessBatch(ctx context.Context, lookup RuntimeLookup, agents []db.Agent) (map[string]AgentVerdict, error) {
	verdicts := make(map[string]AgentVerdict, len(agents))
	if len(agents) == 0 {
		return verdicts, nil
	}

	var runtimeAgents []db.Agent
	runtimeIDs := make([]pgtype.UUID, 0, len(agents))
	for _, agent := range agents {
		agentID := util.UUIDToString(agent.ID)
		if agent.ArchivedAt.Valid {
			verdicts[agentID] = AgentVerdict{
				Availability: AgentBlocked,
				Reason:       dispatch.ReasonTargetUnavailable,
				Detail:       "agent is archived",
			}
			continue
		}
		if !agent.RuntimeID.Valid {
			if roleRunEnabledWithFlags(ctx, lookup.FeatureFlags, agent) {
				verdicts[agentID] = AgentVerdict{Availability: AgentAvailable}
			} else {
				verdicts[agentID] = AgentVerdict{
					Availability: AgentBlocked,
					Reason:       dispatch.ReasonAgentRuntimeRequired,
					Detail:       "agent has no runtime bound",
				}
			}
			continue
		}
		runtimeAgents = append(runtimeAgents, agent)
		runtimeIDs = append(runtimeIDs, agent.RuntimeID)
	}

	if len(runtimeIDs) == 0 {
		return verdicts, nil
	}

	runtimesByID, err := lookup.GetMany(ctx, runtimeIDs)
	if err != nil {
		return verdicts, err
	}
	for _, agent := range runtimeAgents {
		rt, ok := runtimesByID[util.UUIDToString(agent.RuntimeID)]
		if !ok {
			continue
		}
		verdicts[util.UUIDToString(agent.ID)] = runtimeVerdict(rt, agent)
	}
	return verdicts, nil
}
