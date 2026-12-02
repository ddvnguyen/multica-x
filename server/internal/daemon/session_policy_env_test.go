package daemon

// M-684 S2: the resolved session policy reaches the provider as environment
// knobs. These tests pin the mapping (which variable, which value), the
// no-op accounting for harnesses without a knob, and the precedence that
// matters to an operator: custom_env still wins.

import (
	"encoding/json"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/multica-ai/multica/server/pkg/sessionpolicy"
)

func sessionPolicyWith(autoCompact int64, cacheWrite string) *sessionpolicy.Policy {
	return &sessionpolicy.Policy{
		AutoCompactTokens: &autoCompact,
		CacheWritePolicy:  &cacheWrite,
	}
}

func TestApplySessionPolicyEnvClaude(t *testing.T) {
	// The window is the trigger plus Claude Code's own 33k downward offset, so
	// the harness compacts at the trigger the policy states (M-666).
	env := map[string]string{}
	applySessionPolicyEnv(env, "claude", sessionPolicyWith(150000, sessionpolicy.CacheWrite1h))

	if got, want := env[claudeAutoCompactWindowEnv], "183000"; got != want {
		t.Fatalf("%s = %q, want %q", claudeAutoCompactWindowEnv, got, want)
	}
	if got, want := env[claudePromptCacheTTLEnv], sessionpolicy.CacheWrite1h; got != want {
		t.Fatalf("%s = %q, want %q", claudePromptCacheTTLEnv, got, want)
	}

	// A provider_default or off cache policy must not name a TTL: provider_default
	// is "leave the provider alone", and off is reported as a no-op rather than
	// silently written as a TTL the harness does not have.
	for _, cacheWrite := range []string{sessionpolicy.CacheWriteProviderDefault, sessionpolicy.CacheWriteOff} {
		env := map[string]string{}
		applySessionPolicyEnv(env, "claude", sessionPolicyWith(200000, cacheWrite))
		if _, ok := env[claudePromptCacheTTLEnv]; ok {
			t.Fatalf("cache policy %q set %s = %q", cacheWrite, claudePromptCacheTTLEnv, env[claudePromptCacheTTLEnv])
		}
	}

	// A claim with no policy (an older server) must produce exactly S1's
	// behaviour: the 200k trigger as a 233k window, and no cache TTL at all.
	env = map[string]string{}
	applySessionPolicyEnv(env, "claude", nil)
	if got, want := env[claudeAutoCompactWindowEnv], "233000"; got != want {
		t.Fatalf("nil policy %s = %q, want %q", claudeAutoCompactWindowEnv, got, want)
	}
	if _, ok := env[claudePromptCacheTTLEnv]; ok {
		t.Fatalf("nil policy set %s", claudePromptCacheTTLEnv)
	}
}

func TestApplySessionPolicyEnvSkipsHarnessesWithoutKnobs(t *testing.T) {
	// Only Claude has a verified environment knob. Codex takes the trigger as a
	// launch argument, and every other harness must stay untouched rather than
	// receive a variable it does not read.
	for _, provider := range []string{"codex", "omp", "opencode", "pi", "codebuddy", "antigravity"} {
		env := map[string]string{}
		applySessionPolicyEnv(env, provider, sessionPolicyWith(120000, sessionpolicy.CacheWrite5m))
		if len(env) != 0 {
			t.Fatalf("%s env = %v, want no session-policy variables", provider, env)
		}
	}
}

func TestCustomEnvWinsOverSessionPolicyEnv(t *testing.T) {
	// The policy writes into the base task environment; custom_env is layered
	// over it afterwards, so an agent that pins its own window keeps it. This
	// is the precedence S1's auto-compact default already had, and the policy
	// must not quietly change it.
	env := map[string]string{}
	applySessionPolicyEnv(env, "claude", sessionPolicyWith(200000, sessionpolicy.CacheWrite5m))
	layerCustomEnvAndHermesHome(env, map[string]string{
		claudeAutoCompactWindowEnv: "400000",
		claudePromptCacheTTLEnv:    "1h",
	}, "", slog.Default())

	if got, want := env[claudeAutoCompactWindowEnv], "400000"; got != want {
		t.Fatalf("custom %s = %q, want %q", claudeAutoCompactWindowEnv, got, want)
	}
	if got, want := env[claudePromptCacheTTLEnv], "1h"; got != want {
		t.Fatalf("custom %s = %q, want %q", claudePromptCacheTTLEnv, got, want)
	}
}

// A claim from a server that predates S2 simply has no field. That must read
// as nil (S1's built-ins), never as an error and never as a zero policy whose
// 0m window would disable resume.
func TestClaimWithoutSessionPolicyKeepsS1Behaviour(t *testing.T) {
	var legacy Task
	if err := json.Unmarshal([]byte(`{"id":"t1","provider":"claude"}`), &legacy); err != nil {
		t.Fatalf("legacy claim: %v", err)
	}
	if legacy.EffectiveSessionPolicy != nil {
		t.Fatalf("legacy claim policy = %+v, want nil", legacy.EffectiveSessionPolicy)
	}
	cfg := sessionGateConfigForPolicy(legacy.EffectiveSessionPolicy)
	if cfg.Policy != sessionGateResumeWithinWindow || cfg.ResumeMaxIdle != 60*time.Minute || cfg.ContextCeiling != 264000 {
		t.Fatalf("legacy gate = %+v, want S1 built-ins", cfg)
	}

	var current Task
	if err := json.Unmarshal([]byte(`{"id":"t2","provider":"claude","effective_session_policy":{"policy":"always_new","context_ceiling_tokens":150000}}`), &current); err != nil {
		t.Fatalf("current claim: %v", err)
	}
	if current.EffectiveSessionPolicy == nil {
		t.Fatal("current claim dropped its policy")
	}
	cfg = sessionGateConfigForPolicy(current.EffectiveSessionPolicy)
	if cfg.Policy != sessionGateAlwaysNew || cfg.ContextCeiling != 150000 {
		t.Fatalf("current gate = %+v", cfg)
	}
}

// A claim with no policy must not pin Codex either: S1 sent no argument, and
// the built-in 200k trigger is not something an older server asked for.
func TestSessionPolicyAutoCompactIsZeroWithoutPolicy(t *testing.T) {
	if got := sessionPolicyAutoCompact(nil); got != 0 {
		t.Fatalf("nil policy auto-compact = %d, want 0 (no argument)", got)
	}
	value := int64(150000)
	policy := &sessionpolicy.Policy{AutoCompactTokens: &value}
	if got := sessionPolicyAutoCompact(policy); got != 150000 {
		t.Fatalf("resolved auto-compact = %d, want 150000", got)
	}
}

func TestSessionPolicyNoOps(t *testing.T) {
	// Claude honours both settings: nothing to report.
	if noops := sessionPolicyNoOps("claude", sessionPolicyWith(150000, sessionpolicy.CacheWrite5m)); len(noops) != 0 {
		t.Fatalf("claude no-ops = %v, want none", noops)
	}
	// Codex honours auto-compact as an argument but has no cache-TTL switch.
	noops := sessionPolicyNoOps("codex", sessionPolicyWith(150000, sessionpolicy.CacheWrite1h))
	if len(noops) != 1 || !strings.Contains(noops[0], "cache_write_policy") {
		t.Fatalf("codex no-ops = %v, want only the cache TTL one", noops)
	}
	// OMP honours neither: both must be reported, or the operator believes the
	// setting took effect when the run ignored it.
	noops = sessionPolicyNoOps("omp", sessionPolicyWith(150000, sessionpolicy.CacheWrite1h))
	if len(noops) != 2 {
		t.Fatalf("omp no-ops = %v, want both", noops)
	}
	// Defaults are not no-ops: there is nothing to wire when the policy asks
	// for the built-in behaviour.
	if noops := sessionPolicyNoOps("omp", nil); len(noops) != 0 {
		t.Fatalf("nil policy no-ops = %v, want none", noops)
	}
	// off is always a no-op, because no harness has a verified cache-disable
	// switch and writing a TTL of "off" would be a lie.
	noops = sessionPolicyNoOps("claude", sessionPolicyWith(200000, sessionpolicy.CacheWriteOff))
	if len(noops) != 1 || !strings.Contains(noops[0], "off") {
		t.Fatalf("off no-ops = %v, want the cache-disable one", noops)
	}
}
