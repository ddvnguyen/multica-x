package sessionpolicy

// M-684 (S2): the settings contract's acceptance checks, without a database:
// field-level Agent > Runtime > BuiltinDefaults merge, reset-to-inherited (null
// inherits), the post-merge clamp and fork default, validation errors, and
// backward compatibility with rows written before the contract existed.

import (
	"encoding/json"
	"strings"
	"testing"
)

func ptr[T any](v T) *T { return &v }

func TestMergeFallsBackToBuiltins(t *testing.T) {
	effective := Merge(nil, nil)
	if got := *effective.Policy; got != PolicyResumeWithinWindow {
		t.Errorf("policy = %q, want the S1 default", got)
	}
	if got := *effective.ResumeMaxIdleMinutes; got != DefaultResumeMaxIdleMinutes {
		t.Errorf("resume_max_idle_minutes = %d, want %d", got, DefaultResumeMaxIdleMinutes)
	}
	if got := *effective.ContextCeilingTokens; got != DefaultContextCeilingTokens {
		t.Errorf("context_ceiling_tokens = %d, want %d", got, DefaultContextCeilingTokens)
	}
	if got := *effective.AutoCompactTokens; got != DefaultAutoCompactTokens {
		t.Errorf("auto_compact_tokens = %d, want %d", got, DefaultAutoCompactTokens)
	}
	if got := *effective.CacheWritePolicy; got != CacheWriteProviderDefault {
		t.Errorf("cache_write_policy = %q, want provider_default", got)
	}
	if got := *effective.ForkWhenWarm; got {
		t.Error("fork_when_warm = true under resume_within_window, want false")
	}
}

func TestMergeAgentOverRuntime(t *testing.T) {
	runtimePolicy := &Policy{
		CacheWritePolicy:     ptr(CacheWrite1h),
		ResumeMaxIdleMinutes: ptr(120),
		ContextCeilingTokens: ptr(int64(300000)),
	}
	agentPolicy := &Policy{
		// Overrides only the resume window; everything else inherits.
		ResumeMaxIdleMinutes: ptr(15),
	}

	effective := Merge(agentPolicy, runtimePolicy)
	if got := *effective.ResumeMaxIdleMinutes; got != 15 {
		t.Errorf("agent override lost: resume_max_idle_minutes = %d, want 15", got)
	}
	if got := *effective.CacheWritePolicy; got != CacheWrite1h {
		t.Errorf("runtime value not inherited: cache_write_policy = %q, want 1h", got)
	}
	if got := *effective.ContextCeilingTokens; got != 300000 {
		t.Errorf("runtime value not inherited: context_ceiling_tokens = %d, want 300000", got)
	}
	if got := *effective.AutoCompactTokens; got != DefaultAutoCompactTokens {
		t.Errorf("builtin not applied: auto_compact_tokens = %d, want %d", got, DefaultAutoCompactTokens)
	}
}

// TestMergeNullResetsToInherited pins the reset-to-inherited gesture: a level
// that leaves a field unset (JSON null) takes the next level's value, it does
// not pin the default.
func TestMergeNullResetsToInherited(t *testing.T) {
	runtimePolicy := &Policy{ResumeMaxIdleMinutes: ptr(30)}
	agentPolicy, err := Decode([]byte(`{"resume_max_idle_minutes":null,"policy":"always_new"}`))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	effective := Merge(agentPolicy, runtimePolicy)
	if got := *effective.ResumeMaxIdleMinutes; got != 30 {
		t.Errorf("null must inherit the runtime value: got %d, want 30", got)
	}
	if got := *effective.Policy; got != PolicyAlwaysNew {
		t.Errorf("set field lost: policy = %q, want always_new", got)
	}
}

// TestMergeClampsAutoCompactToCeiling covers the #420 review note: validation
// runs per level, so an agent that lowers only the ceiling can leave the
// inherited auto-compact above it.
func TestMergeClampsAutoCompactToCeiling(t *testing.T) {
	agentPolicy := &Policy{ContextCeilingTokens: ptr(int64(150000))}
	effective := Merge(agentPolicy, nil)
	if got := *effective.ContextCeilingTokens; got != 150000 {
		t.Fatalf("ceiling = %d, want 150000", got)
	}
	if got := *effective.AutoCompactTokens; got != 150000 {
		t.Fatalf("auto_compact_tokens = %d, want it clamped to the 150000 ceiling", got)
	}
	// A legal pair is untouched.
	effective = Merge(&Policy{ContextCeilingTokens: ptr(int64(400000)), AutoCompactTokens: ptr(int64(200000))}, nil)
	if got := *effective.AutoCompactTokens; got != 200000 {
		t.Fatalf("legal auto_compact_tokens = %d, want 200000", got)
	}
}

// TestMergeDefaultsForkWhenWarm pins the #420 review note: fork_when_warm is
// true only for fork_on_new_thread.
func TestMergeDefaultsForkWhenWarm(t *testing.T) {
	cases := []struct {
		name   string
		policy string
		want   bool
	}{
		{name: "resume_within_window", policy: PolicyResumeWithinWindow, want: false},
		{name: "always_new", policy: PolicyAlwaysNew, want: false},
		{name: "always_resume", policy: PolicyAlwaysResume, want: false},
		{name: "fork_on_new_thread", policy: PolicyForkOnNewThread, want: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			effective := Merge(&Policy{Policy: ptr(tc.policy)}, nil)
			if got := *effective.ForkWhenWarm; got != tc.want {
				t.Fatalf("fork_when_warm = %v, want %v", got, tc.want)
			}
		})
	}
	// An explicit false survives even under fork_on_new_thread.
	effective := Merge(&Policy{Policy: ptr(PolicyForkOnNewThread), ForkWhenWarm: ptr(false)}, nil)
	if *effective.ForkWhenWarm {
		t.Fatal("explicit fork_when_warm=false was overwritten")
	}
}

func TestDecodeLegacyRows(t *testing.T) {
	for _, raw := range []string{"", "  ", "null", "{}"} {
		policy, err := Decode([]byte(raw))
		if err != nil {
			t.Fatalf("%q: %v", raw, err)
		}
		if policy != nil {
			t.Fatalf("%q parsed to %+v, want nil (nothing set)", raw, policy)
		}
	}
	// A row written after S2 round-trips.
	original := &Policy{Policy: ptr(PolicyForkOnNewThread), ForkWhenWarm: ptr(true)}
	encoded, err := Encode(original)
	if err != nil {
		t.Fatalf("encode: %v", err)
	}
	decoded, err := Decode(encoded)
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	if decoded == nil || *decoded.Policy != PolicyForkOnNewThread || !*decoded.ForkWhenWarm {
		t.Fatalf("round trip = %+v", decoded)
	}
}

// TestDecodeToleratesUnknownFields covers the rolling-deploy case: a row
// written by a newer server must not stop an older one from claiming work.
func TestDecodeToleratesUnknownFields(t *testing.T) {
	policy, err := Decode([]byte(`{"cache_write_policy":"5m","future_field":1}`))
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	if policy == nil || *policy.CacheWritePolicy != CacheWrite5m {
		t.Fatalf("policy = %+v", policy)
	}
}

func TestDecodeStrictRejectsUnknownFields(t *testing.T) {
	// A typo must fail loudly instead of silently inheriting: a silently
	// ignored key is a setting the operator thinks they changed.
	if _, err := DecodeStrict([]byte(`{"cache_write_ttl":"5m"}`)); err == nil {
		t.Fatal("unknown field accepted")
	}
}

func TestValidate(t *testing.T) {
	cases := []struct {
		name    string
		policy  Policy
		wantErr string
	}{
		{name: "empty is legal", policy: Policy{}},
		{
			name:   "all documented values",
			policy: Policy{Policy: ptr(PolicyForkOnNewThread), Scope: ptr(ScopeThread), CacheWritePolicy: ptr(CacheWrite5m), ResumeMaxIdleMinutes: ptr(0), ForkMaxIdleMinutes: ptr(0), ContextCeilingTokens: ptr(int64(264000)), AutoCompactTokens: ptr(int64(200000))},
		},
		{name: "unknown policy", policy: Policy{Policy: ptr("sometimes")}, wantErr: "policy"},
		{name: "unknown scope", policy: Policy{Scope: ptr("workspace")}, wantErr: "scope"},
		{name: "unknown cache write policy", policy: Policy{CacheWritePolicy: ptr("10m")}, wantErr: "cache_write_policy"},
		{name: "negative resume window", policy: Policy{ResumeMaxIdleMinutes: ptr(-1)}, wantErr: "resume_max_idle_minutes"},
		{name: "absurd resume window", policy: Policy{ResumeMaxIdleMinutes: ptr(maxSessionIdleMinutes + 1)}, wantErr: "resume_max_idle_minutes"},
		{name: "zero ceiling", policy: Policy{ContextCeilingTokens: ptr(int64(0))}, wantErr: "context_ceiling_tokens"},
		{name: "compaction above the ceiling", policy: Policy{ContextCeilingTokens: ptr(int64(100000)), AutoCompactTokens: ptr(int64(200000))}, wantErr: "above context_ceiling_tokens"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.policy.Validate()
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				return
			}
			if err == nil {
				t.Fatalf("want an error mentioning %q", tc.wantErr)
			}
			if !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("error %q does not mention %q", err, tc.wantErr)
			}
		})
	}
}

func TestResolvedForkMaxIdleMinutes(t *testing.T) {
	cases := []struct {
		name   string
		policy Policy
		want   int
	}{
		{name: "explicit bound wins", policy: Policy{ForkMaxIdleMinutes: ptr(12)}, want: 12},
		{name: "default writes stay short", policy: Policy{CacheWritePolicy: ptr(CacheWriteProviderDefault)}, want: 5},
		{name: "5m writes stay short", policy: Policy{CacheWritePolicy: ptr(CacheWrite5m)}, want: 5},
		{name: "1h writes fork within the hour", policy: Policy{CacheWritePolicy: ptr(CacheWrite1h)}, want: 60},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.policy.ResolvedForkMaxIdleMinutes(); got != tc.want {
				t.Fatalf("resolved = %d, want %d", got, tc.want)
			}
		})
	}
}

// TestJSONKeepsNullDistinct is the property the whole contract rests on: an
// unset field must survive as "absent", never as a zero value, or
// reset-to-inherited silently pins 0/"" at that level.
func TestJSONKeepsNullDistinct(t *testing.T) {
	policy := Policy{ResumeMaxIdleMinutes: ptr(0)}
	raw, err := json.Marshal(policy)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if strings.Contains(string(raw), "\"policy\"") {
		t.Fatalf("unset field was emitted: %s", raw)
	}
	if !strings.Contains(string(raw), "\"resume_max_idle_minutes\":0") {
		t.Fatalf("a real zero was dropped: %s", raw)
	}
}

func TestFromAgentConfig(t *testing.T) {
	// Every "nothing set here" shape reads as nil, so rows written before S2
	// keep inheriting without a migration backfill.
	for _, raw := range []string{"", "{}", "null", `{"other_setting":1}`} {
		policy, err := FromAgentConfig([]byte(raw))
		if err != nil {
			t.Fatalf("%q: %v", raw, err)
		}
		if policy != nil {
			t.Fatalf("%q parsed to %+v, want nil", raw, policy)
		}
	}

	policy, err := FromAgentConfig([]byte(`{"session_policy":{"cache_write_policy":"1h"},"other":true}`))
	if err != nil {
		t.Fatalf("read override: %v", err)
	}
	if policy == nil || policy.CacheWritePolicy == nil || *policy.CacheWritePolicy != CacheWrite1h {
		t.Fatalf("override = %+v, want cache_write_policy 1h", policy)
	}

	// A broken runtime_config must surface, not silently fall back.
	if _, err := FromAgentConfig([]byte(`{"session_policy":`)); err == nil {
		t.Fatal("truncated runtime_config accepted")
	}
}

// M-1008: family/catalog ceiling defaults when nothing explicit is set.
func TestModelDefaultContextCeiling(t *testing.T) {
	cases := []struct {
		name          string
		provider      string
		model         string
		catalogWindow int64
		want          int64
	}{
		{"gemini 1m family", "antigravity", "gemini-4-hydrogen-high", 0, 850000},
		{"explicit 1m tag", "claude", "claude-sonnet-4-5[1m]", 0, 850000},
		{"codex family", "codex", "gpt-5-codex", 0, 340000},
		{"codex by model", "opencode", "openai/gpt-5-codex", 0, 340000},
		{"200k claude", "claude", "claude-sonnet-4-5", 0, 170000},
		{"unknown keeps built-in", "dsh", "some-local-model", 0, DefaultContextCeilingTokens},
		{"catalog window at 85pct", "dsh", "some-local-model", 400000, 340000},
		{"catalog beats family", "antigravity", "gemini-x", 200000, 170000},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := ModelDefaultContextCeiling(tc.provider, tc.model, tc.catalogWindow); got != tc.want {
				t.Fatalf("ModelDefaultContextCeiling(%q, %q, %d) = %d, want %d", tc.provider, tc.model, tc.catalogWindow, got, tc.want)
			}
		})
	}
}

// M-1008 precedence: Agent explicit > tier explicit > Runtime explicit >
// model default. A genuine 280000 anywhere explicit is honored exactly.
func TestResolveEffectiveContextCeilings(t *testing.T) {
	agentCeiling := ptr(int64(280000))
	tierCeiling := ptr(int64(450000))
	runtimeCeiling := ptr(int64(300000))

	// Family default when nothing is explicit: 454115 on a Gemini model fits.
	effective := ResolveEffective(nil, nil, nil, "antigravity", "gemini-4-hydrogen-high", 0)
	if got := effective.ContextCeiling(); got != 850000 {
		t.Fatalf("gemini default ceiling = %d, want 850000", got)
	}

	// Tier explicit beats runtime explicit and the family default.
	effective = ResolveEffective(nil, &Policy{ContextCeilingTokens: runtimeCeiling}, tierCeiling, "antigravity", "gemini-4-hydrogen-high", 0)
	if got := effective.ContextCeiling(); got != 450000 {
		t.Fatalf("tier ceiling = %d, want 450000", got)
	}

	// Agent explicit beats tier explicit — a genuine 280000 is honored.
	effective = ResolveEffective(&Policy{ContextCeilingTokens: agentCeiling}, &Policy{ContextCeilingTokens: runtimeCeiling}, tierCeiling, "codex", "gpt-5-codex", 0)
	if got := effective.ContextCeiling(); got != 280000 {
		t.Fatalf("agent genuine-280k ceiling = %d, want 280000", got)
	}

	// A genuine tier 280000 is honored too (no sentinel).
	genuine := ptr(int64(280000))
	effective = ResolveEffective(nil, nil, genuine, "antigravity", "gemini-4-hydrogen-high", 0)
	if got := effective.ContextCeiling(); got != 280000 {
		t.Fatalf("tier genuine-280k ceiling = %d, want 280000", got)
	}

	// Runtime explicit beats the family default.
	effective = ResolveEffective(nil, &Policy{ContextCeilingTokens: runtimeCeiling}, nil, "codex", "gpt-5-codex", 0)
	if got := effective.ContextCeiling(); got != 300000 {
		t.Fatalf("runtime ceiling = %d, want 300000", got)
	}

	// Codex family default.
	effective = ResolveEffective(nil, nil, nil, "codex", "gpt-5-codex", 0)
	if got := effective.ContextCeiling(); got != 340000 {
		t.Fatalf("codex default ceiling = %d, want 340000", got)
	}

	// The lowered tier ceiling re-clamps the inherited auto-compact.
	effective = ResolveEffective(nil, nil, ptr(int64(150000)), "antigravity", "gemini-4-hydrogen-high", 0)
	if got := effective.ContextCeiling(); got != 150000 {
		t.Fatalf("lowered ceiling = %d, want 150000", got)
	}
	if got := effective.AutoCompact(); got != 150000 {
		t.Fatalf("auto-compact = %d, want clamped to 150000", got)
	}
}

// TestClaudeAutoCompactWindow keeps the single source of the 233000 constant:
// a 200k trigger plus the 33k offset the Claude CLI reserves.
func TestClaudeAutoCompactWindow(t *testing.T) {
	if got := ClaudeAutoCompactWindow(DefaultAutoCompactTokens); got != 233000 {
		t.Fatalf("window for a 200k trigger = %d, want 233000", got)
	}
}
