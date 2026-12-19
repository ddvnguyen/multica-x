package daemon

// Session-policy environment wiring (M-684 S2), extracted verbatim from
// daemon.go into this fork-owned file (M-916 ratchet offset): same
// package, same behaviour, no upstream-file diff.

import (
	"fmt"
	"strconv"

	"github.com/multica-ai/multica/server/pkg/sessionpolicy"
)

// claudeAutoCompactWindowEnv is Claude Code's auto-compact window in tokens.
// Claude Code compacts at that window minus 33k (see
// sessionpolicy.ClaudeAutoCompactWindowOffset), so the env value is derived
// from the resolved policy's trigger rather than hard-coded. An agent can
// raise the bound again through custom_env, which layers on top.
const claudeAutoCompactWindowEnv = "CLAUDE_CODE_AUTO_COMPACT_WINDOW"

// claudePromptCacheTTLEnv selects the provider cache-write TTL Claude Code
// asks for: "5m" or "1h" (M-684 S2). Unset keeps the provider default, and
// custom_env still wins because it layers on top of this environment.
const claudePromptCacheTTLEnv = "CLAUDE_CODE_PROMPT_CACHE_TTL"

// applySessionPolicyEnv turns the resolved session policy into the provider
// environment knobs this daemon can honour (M-684 S2).
//
// It writes into the task's base environment, which the agent's custom_env
// layers on top of, so custom_env still wins — the same precedence the
// pre-policy auto-compact default had. Settings the harness cannot honour are
// reported by sessionPolicyNoOps, which the run log records.
func applySessionPolicyEnv(env map[string]string, provider string, policy *sessionpolicy.Policy) {
	autoCompact, cacheWrite := sessionPolicyValues(policy)
	if provider != "claude" {
		// Codex takes auto-compact as a launch argument; nothing else has a
		// verified environment knob.
		return
	}
	env[claudeAutoCompactWindowEnv] = strconv.FormatInt(sessionpolicy.ClaudeAutoCompactWindow(autoCompact), 10)
	if cacheWrite == sessionpolicy.CacheWrite5m || cacheWrite == sessionpolicy.CacheWrite1h {
		env[claudePromptCacheTTLEnv] = cacheWrite
	}
}

// sessionPolicyValues reads the two backend-facing settings off the resolved
// policy, filling in the built-ins for a claim that carries none.
func sessionPolicyValues(policy *sessionpolicy.Policy) (autoCompact int64, cacheWrite string) {
	autoCompact = int64(sessionpolicy.DefaultAutoCompactTokens)
	cacheWrite = sessionpolicy.CacheWriteProviderDefault
	if policy == nil {
		return autoCompact, cacheWrite
	}
	if policy.CacheWritePolicy != nil {
		cacheWrite = *policy.CacheWritePolicy
	}
	return policy.AutoCompact(), cacheWrite
}

// sessionPolicyAutoCompact is the resolved auto-compact trigger for a harness
// that takes it as an argument. A claim with no policy (an older server) returns
// 0 so the backend sends nothing at all: S1 pinned no trigger, and inventing the
// built-in one here would silently change what an older server's run does.
func sessionPolicyAutoCompact(policy *sessionpolicy.Policy) int64 {
	if policy == nil {
		return 0
	}
	return policy.AutoCompact()
}

// sessionPolicyNoOps names every resolved setting the harness cannot honour,
// so the run log records the no-op instead of the operator believing it took
// effect. An unset/default setting is not a no-op — there is nothing to wire.
func sessionPolicyNoOps(provider string, policy *sessionpolicy.Policy) []string {
	autoCompact, cacheWrite := sessionPolicyValues(policy)
	var noops []string
	if provider != "claude" && provider != "codex" && autoCompact != sessionpolicy.DefaultAutoCompactTokens {
		noops = append(noops, fmt.Sprintf("auto_compact_tokens %d: no verified auto-compact knob for %s", autoCompact, provider))
	}
	switch cacheWrite {
	case sessionpolicy.CacheWriteProviderDefault:
	case sessionpolicy.CacheWriteOff:
		noops = append(noops, "cache_write_policy off: no verified cache-disable switch for "+provider)
	default:
		if provider != "claude" {
			noops = append(noops, fmt.Sprintf("cache_write_policy %s: no verified cache-TTL knob for %s", cacheWrite, provider))
		}
	}
	return noops
}
