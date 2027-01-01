package handler

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"sync"

	"github.com/jackc/pgx/v5"
	"github.com/multica-ai/multica/server/internal/middleware"
	"github.com/multica-ai/multica/server/internal/projectaccess"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// actingOriginatorFromRequest returns the acting user for an approved mag_ token
// (M-1195), or "" when none.
func actingOriginatorFromRequest(r *http.Request) string {
	return middleware.ActingForUserIDFromContext(r.Context())
}

// ctxKeyAgentAccessCache carries a per-request memo cache in the context,
// following the same pattern as SetMemberContext in the middleware package.
type ctxKeyAgentAccessCache struct{}

type agentAccessCacheEntry struct {
	allowed  map[string]struct{}
	ok       bool
	computed bool
}

type agentAccessCache struct {
	mu sync.Mutex
	m  map[string]agentAccessCacheEntry
}

func agentAccessCacheFor(ctx context.Context) *agentAccessCache {
	if v := ctx.Value(ctxKeyAgentAccessCache{}); v != nil {
		if c, ok := v.(*agentAccessCache); ok {
			return c
		}
	}
	return nil
}

// WithAgentAccessCache injects a fresh per-request memo cache into ctx.
func WithAgentAccessCache(ctx context.Context) context.Context {
	return context.WithValue(ctx, ctxKeyAgentAccessCache{}, &agentAccessCache{m: map[string]agentAccessCacheEntry{}})
}

// AgentAccessCacheFromContext returns the cache injected in ctx, if any.
func AgentAccessCacheFromContext(ctx context.Context) *agentAccessCache {
	if v := ctx.Value(ctxKeyAgentAccessCache{}); v != nil {
		if c, ok := v.(*agentAccessCache); ok {
			return c
		}
	}
	return nil
}

// AgentAccessCacheMiddleware injects a per-request memo cache into the
// request context for all downstream handlers.
func AgentAccessCacheMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := WithAgentAccessCache(r.Context())
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// invokeAgentDecisionMMX is the fork-owned implementation of invokeAgentDecision
// extracted from agent_access.go (Tier 3 seam) so single-agent and batched
// invocation checks share one pure allow-list evaluator.
func (h *Handler) invokeAgentDecisionMMX(ctx context.Context, q *db.Queries, agent db.Agent, actorType, actorID, originatorUserID, workspaceID string) bool {
	effectiveUser := actorID
	if actorType != "member" {
		// agent / system: never trust the immediate principal, only the
		// resolved human originator at the top of the chain.
		effectiveUser = originatorUserID
	}

	isWorkspaceMember := false
	if effectiveUser != "" {
		m, err := h.getWorkspaceMemberWithQueries(ctx, q, effectiveUser, workspaceID)
		if errors.Is(err, pgx.ErrNoRows) {
			// The human behind the chain has left the workspace. Nothing
			// they started may trigger new runs, including a server-side
			// replay of comments their agent posted while they were a
			// member, so the workspace-internal exception below must not
			// stand in for them.
			return false
		}
		if err != nil {
			return false
		}
		// Guests never run agents (MUL-9420), not even one they owned
		// before becoming a guest.
		if projectaccess.IsGuestRole(m.Role) {
			return false
		}
		isWorkspaceMember = true
	}

	// The agent owner may always invoke their own agent.
	if effectiveUser != "" && uuidToString(agent.OwnerID) == effectiveUser {
		return true
	}

	if agent.PermissionMode != "public_to" {
		// private (or any unknown mode) is deny-by-default: no admin bypass,
		// no A2A bypass. Only the owner branch above passes.
		return false
	}

	targets, err := q.ListAgentInvocationTargets(ctx, agent.ID)
	if err != nil {
		return false
	}

	return evaluateInvocationTargets(targets, actorType, effectiveUser, isWorkspaceMember)
}

// evaluateInvocationTargets checks whether a caller is admitted by a
// `public_to` agent's allow-list targets.
func evaluateInvocationTargets(targets []db.AgentInvocationTarget, actorType, effectiveUser string, isWorkspaceMember bool) bool {
	// Agents and system triggers are workspace-internal principals: a
	// workspace target admits them even when no human originator resolved.
	// This is a DELIBERATE, product-approved exception (MUL-3963): webhook /
	// system / workspace-wide automation must be able to trigger a
	// `public_to workspace` agent even though there is no human at the top of
	// the chain. It is scoped tightly — it ONLY relaxes the *workspace* target.
	// member/team targets still require a resolved human originator to match,
	// so an unattributed agent/system trigger FAILS CLOSED against a
	// member-/team-scoped private-ish allow-list and can never smuggle itself
	// onto someone's specific-people grant.
	workspaceBroad := actorType == "agent" || actorType == "system"

	for _, t := range targets {
		switch t.TargetType {
		case "workspace":
			if isWorkspaceMember || workspaceBroad {
				return true
			}
		case "member":
			// Requires a resolved human. agent/system triggers with no
			// originator (effectiveUser == "") never match here — fail closed.
			if effectiveUser != "" && uuidToString(t.TargetID) == effectiveUser {
				return true
			}
		case "team":
			// Reserved: team membership does not exist yet in V1, so team
			// targets never admit anyone (also fail-closed for system/agent).
		}
	}
	return false
}

// preloadedInvokeContext holds hoisted caller membership and batch-loaded
// agent_invocation_target rows so multi-mention comment resolution can evaluate
// canInvokeAgent for N agents in O(1) database queries.
type preloadedInvokeContext struct {
	actorType         string
	actorID           string
	originatorUserID  string
	workspaceID       string
	effectiveUser     string
	isWorkspaceMember bool
	memberDenied      bool
	targetsByAgent    map[string][]db.AgentInvocationTarget
	targetsLoaded     bool
}

// preloadInvokeContext loads the caller's workspace membership at most once
// and batch-loads invocation targets for all `public_to` agents in `agents`.
func (h *Handler) preloadInvokeContext(ctx context.Context, agents []db.Agent, actorType, actorID, originatorUserID, workspaceID string) *preloadedInvokeContext {
	effectiveUser := actorID
	if actorType != "member" {
		effectiveUser = originatorUserID
	}

	p := &preloadedInvokeContext{
		actorType:        actorType,
		actorID:          actorID,
		originatorUserID: originatorUserID,
		workspaceID:      workspaceID,
		effectiveUser:    effectiveUser,
	}

	if effectiveUser != "" {
		m, err := h.getWorkspaceMemberWithQueries(ctx, h.Queries, effectiveUser, workspaceID)
		if err != nil || projectaccess.IsGuestRole(m.Role) {
			p.memberDenied = true
			return p
		}
		p.isWorkspaceMember = true
	}

	var publicToAgents []db.Agent
	for _, a := range agents {
		if a.PermissionMode == "public_to" {
			publicToAgents = append(publicToAgents, a)
		}
	}
	if len(publicToAgents) > 0 {
		p.targetsByAgent, p.targetsLoaded = h.loadInvocationTargetsByAgent(ctx, publicToAgents)
	} else {
		p.targetsLoaded = true
	}
	return p
}

// allowed evaluates the pure invocation verdict without emitting logs.
func (p *preloadedInvokeContext) allowed(agent db.Agent) bool {
	if p.memberDenied {
		return false
	}
	if p.effectiveUser != "" && uuidToString(agent.OwnerID) == p.effectiveUser {
		return true
	}
	if agent.PermissionMode != "public_to" {
		return false
	}
	if !p.targetsLoaded {
		return false
	}
	return evaluateInvocationTargets(p.targetsByAgent[uuidToString(agent.ID)], p.actorType, p.effectiveUser, p.isWorkspaceMember)
}

// canInvoke evaluates invocation permission using preloaded data and preserves
// the MUL-6490 warning log when an unattributed delegation chain is denied.
func (p *preloadedInvokeContext) canInvoke(ctx context.Context, agent db.Agent) bool {
	ok := p.allowed(agent)
	if !ok && p.actorType != "member" && p.originatorUserID == "" {
		slog.WarnContext(ctx, "agent invoke denied: delegation chain carries no human originator",
			"agent_id", uuidToString(agent.ID),
			"agent_permission_mode", agent.PermissionMode,
			"actor_type", p.actorType,
			"actor_id", p.actorID,
			"workspace_id", p.workspaceID,
		)
	}
	return ok
}
