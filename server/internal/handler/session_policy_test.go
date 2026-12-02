package handler

// M-684 S2: the write-side validation and the claim-time merge, tested
// without a database. The DB-backed paths (PATCH persistence, claim delivery)
// are covered in CI.

import (
	"encoding/json"
	"testing"

	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/sessionpolicy"
)

func TestParseRuntimeSessionPolicy(t *testing.T) {
	// JSON null clears the runtime level: the agent and the built-ins then
	// decide, which is the reset-to-inherited the settings UI needs. Storing a
	// JSON null blob instead would be a second "unset" form.
	got, err := parseRuntimeSessionPolicy(json.RawMessage("null"))
	if err != nil || got != nil {
		t.Fatalf("null = %q, %v, want nil, nil", got, err)
	}
	got, err = parseRuntimeSessionPolicy(json.RawMessage("{}"))
	if err != nil || got != nil {
		t.Fatalf("{} = %q, %v, want nil, nil", got, err)
	}

	got, err = parseRuntimeSessionPolicy(json.RawMessage(`{"policy":"always_new","scope":"thread"}`))
	if err != nil {
		t.Fatalf("valid policy: %v", err)
	}
	decoded, err := sessionpolicy.Decode(got)
	if err != nil || decoded == nil || decoded.Policy == nil || *decoded.Policy != sessionpolicy.PolicyAlwaysNew {
		t.Fatalf("round trip = %+v, %v", decoded, err)
	}

	// A client typo is a 400, not a silently dropped field: the whole point
	// of the write-side check is that the operator learns the setting did not
	// land.
	if _, err := parseRuntimeSessionPolicy(json.RawMessage(`{"policy":"always_new","resume_max_idle_minute":5}`)); err == nil {
		t.Fatal("unknown field accepted")
	}
	if _, err := parseRuntimeSessionPolicy(json.RawMessage(`{"policy":"sometimes"}`)); err == nil {
		t.Fatal("invalid policy accepted")
	}
	if _, err := parseRuntimeSessionPolicy(json.RawMessage(`{"auto_compact_tokens":0}`)); err == nil {
		t.Fatal("zero auto-compact accepted")
	}
}

func TestResolveEffectiveSessionPolicy(t *testing.T) {
	runtimePolicy := []byte(`{"policy":"always_resume","resume_max_idle_minutes":5}`)
	agentConfig := []byte(`{"session_policy":{"cache_write_policy":"1h"}}`)

	effective := resolveEffectiveSessionPolicy(
		db.AgentRuntime{SessionPolicy: runtimePolicy},
		db.Agent{RuntimeConfig: agentConfig},
	)
	if effective.Policy == nil || *effective.Policy != sessionpolicy.PolicyAlwaysResume {
		t.Fatalf("policy = %v, want the runtime's", effective.Policy)
	}
	if effective.CacheWritePolicy == nil || *effective.CacheWritePolicy != sessionpolicy.CacheWrite1h {
		t.Fatalf("cache = %v, want the agent's", effective.CacheWritePolicy)
	}

	// A stored value that cannot be parsed is logged and ignored: one bad row
	// must not block every claim on the runtime, and dropping it falls back to
	// exactly the level an operator would expect.
	effective = resolveEffectiveSessionPolicy(
		db.AgentRuntime{SessionPolicy: []byte(`{"policy":`)},
		db.Agent{RuntimeConfig: []byte(`{"session_policy":{"policy":"always_new"}}`)},
	)
	if effective.Policy == nil || *effective.Policy != sessionpolicy.PolicyAlwaysNew {
		t.Fatalf("policy = %v, want the agent's after a broken runtime value", effective.Policy)
	}

	// A level that decodes but cannot be honoured is ignored too. A stored
	// auto_compact_tokens: 0 would derive a 33000-token Claude window — a run
	// no operator asked for — so it must be dropped like a parse failure.
	effective = resolveEffectiveSessionPolicy(
		db.AgentRuntime{SessionPolicy: []byte(`{"auto_compact_tokens":0}`)},
		db.Agent{},
	)
	if effective.AutoCompact() != sessionpolicy.DefaultAutoCompactTokens {
		t.Fatalf("auto-compact = %d, want the built-in after an invalid stored level", effective.AutoCompact())
	}

	// Both stored levels broken or absent: the built-ins, never a zero policy.
	effective = resolveEffectiveSessionPolicy(db.AgentRuntime{}, db.Agent{})
	if effective.Policy == nil || *effective.Policy != sessionpolicy.PolicyResumeWithinWindow {
		t.Fatalf("policy = %v, want the built-in", effective.Policy)
	}
	if effective.ResumeMaxIdleMinutes == nil || *effective.ResumeMaxIdleMinutes != sessionpolicy.DefaultResumeMaxIdleMinutes {
		t.Fatalf("idle = %v, want the built-in", effective.ResumeMaxIdleMinutes)
	}
}

func TestValidateAgentConfigSessionPolicy(t *testing.T) {
	if err := sessionpolicy.ValidateAgentConfig([]byte(`{"session_policy":{"policy":"always_new"}}`)); err != nil {
		t.Fatalf("valid config rejected: %v", err)
	}
	if err := sessionpolicy.ValidateAgentConfig([]byte(`{"session_policy":{"policy":"nope"}}`)); err == nil {
		t.Fatal("invalid config accepted")
	}
	if err := sessionpolicy.ValidateAgentConfig([]byte(`{"session_policy_misspelt":{}}`)); err != nil {
		// A sibling key is the provider's business and must stay untouched.
		t.Fatalf("unrelated config rejected: %v", err)
	}
	// Other runtime_config keys are the provider's: only session_policy is ours.
	if err := sessionpolicy.ValidateAgentConfig([]byte(`{"gateway":{"token":"x"},"session_policy":null}`)); err != nil {
		t.Fatalf("config with siblings rejected: %v", err)
	}
	if err := sessionpolicy.ValidateAgentConfig([]byte(`{not json`)); err == nil {
		t.Fatal("broken JSON accepted")
	}
}
