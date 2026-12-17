package handler

// M-684 (S2): the session-management settings at the handler layer — the
// write-side validation for both levels, and the claim-time merge that turns
// two stored levels into the one policy a run actually follows.

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"

	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/sessionpolicy"
)

// validateStoredPolicy runs the write-side validation on a value read from
// storage. nil (nothing set at this level) is valid: it inherits.
func validateStoredPolicy(p *sessionpolicy.Policy) error {
	if p == nil {
		return nil
	}
	return p.Validate()
}

// parseRuntimeSessionPolicy decodes the tri-state PATCH field for
// agent_runtime.session_policy: JSON null clears the runtime level (back to the
// built-ins), an object replaces it, and absent (a nil RawMessage) never
// reaches this function because the handler only calls it for a field the
// request actually named.
func parseRuntimeSessionPolicy(raw json.RawMessage) ([]byte, error) {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "null" {
		return nil, nil
	}
	policy, err := sessionpolicy.DecodeStrict(raw)
	if err != nil {
		return nil, err
	}
	if policy == nil {
		// An empty object carries no settings; store NULL rather than a JSON
		// blob that means the same thing, so the column has one "unset" form.
		return nil, nil
	}
	encoded, err := sessionpolicy.Encode(policy)
	if err != nil {
		return nil, fmt.Errorf("session_policy: %w", err)
	}
	return encoded, nil
}

// agentConfigWithSessionPolicy returns runtime_config bytes with its
// session_policy key replaced by raw, or removed when raw is null/empty. Every
// other key is carried through untouched: the agent write path stores the
// override inside runtime_config, but callers must not have to round-trip the
// whole object (whose gateway token is masked on read).
//
// "Removed" is what reset-to-inherited means at the agent level: the field
// falls through to the runtime's value during the claim merge.
func agentConfigWithSessionPolicy(base []byte, raw json.RawMessage) ([]byte, error) {
	policy, err := sessionpolicy.DecodeStrict(raw)
	if err != nil {
		return nil, err
	}
	config := map[string]json.RawMessage{}
	if trimmed := bytes.TrimSpace(base); len(trimmed) > 0 && !bytes.Equal(trimmed, []byte("null")) {
		if err := json.Unmarshal(trimmed, &config); err != nil {
			return nil, fmt.Errorf("decode runtime_config: %w", err)
		}
	}
	if policy == nil {
		delete(config, "session_policy")
	} else {
		if err := policy.Validate(); err != nil {
			return nil, err
		}
		encoded, err := json.Marshal(policy)
		if err != nil {
			return nil, fmt.Errorf("encode session_policy: %w", err)
		}
		config["session_policy"] = encoded
	}
	if len(config) == 0 {
		return nil, nil
	}
	merged, err := json.Marshal(config)
	if err != nil {
		return nil, fmt.Errorf("encode runtime_config: %w", err)
	}
	return merged, nil
}

// resolveEffectiveSessionPolicy merges the two stored levels for one claim
// (Agent > Runtime > built-ins).
//
// A level that fails to parse OR to validate is logged and ignored rather than
// failing the claim: one bad stored value must not stop every run on that
// runtime or agent, and dropping it falls back to exactly the next level an
// operator would expect. Validation matters as much as decoding here — a stored
// `auto_compact_tokens: 0` decodes fine but would derive a 33000-token Claude
// window, which is a run no operator asked for. The returned policy is always
// fully populated.
// tier may be nil (a task with no tier, or a tier that failed to load); the
// model is the run's resolved model override when known. Both only feed the
// context-ceiling fallback (M-1008): the tier's explicit ceiling sits between
// the agent and runtime levels, and provider/model pick the family default
// when nothing explicit is configured.
func resolveEffectiveSessionPolicy(runtime db.AgentRuntime, agent db.Agent, tier *db.ModelTier, taskModel string) *sessionpolicy.Policy {
	var runtimePolicy *sessionpolicy.Policy
	parsed, err := sessionpolicy.Decode(runtime.SessionPolicy)
	if err != nil {
		slog.Warn("claim: ignoring unreadable runtime session policy",
			"runtime_id", uuidToString(runtime.ID), "error", err)
	} else if err := validateStoredPolicy(parsed); err != nil {
		slog.Warn("claim: ignoring invalid runtime session policy",
			"runtime_id", uuidToString(runtime.ID), "error", err)
	} else {
		runtimePolicy = parsed
	}

	var agentPolicy *sessionpolicy.Policy
	parsed, err = sessionpolicy.FromAgentConfig(agent.RuntimeConfig)
	if err != nil {
		slog.Warn("claim: ignoring unreadable agent session policy",
			"agent_id", uuidToString(agent.ID), "error", err)
	} else if err := validateStoredPolicy(parsed); err != nil {
		slog.Warn("claim: ignoring invalid agent session policy",
			"agent_id", uuidToString(agent.ID), "error", err)
	} else {
		agentPolicy = parsed
	}

	var tierCeiling *int64
	provider := runtime.Provider
	model := taskModel
	if tier != nil {
		if tier.ContextCeilingTokens.Valid {
			ceiling := int64(tier.ContextCeilingTokens.Int32)
			tierCeiling = &ceiling
		}
		if tier.Provider != "" {
			provider = tier.Provider
		}
		if model == "" {
			model = tier.Model
		}
	}
	if model == "" && agent.Model.Valid {
		model = agent.Model.String
	}
	// No server-side model catalog carries a context window today (the cached
	// catalog has no such field), so the catalog term is 0 and the family
	// defaults in sessionpolicy carry the fallback.
	effective := sessionpolicy.ResolveEffective(agentPolicy, runtimePolicy, tierCeiling, provider, model, 0)
	return &effective
}
