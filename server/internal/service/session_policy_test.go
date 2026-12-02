package service

// M-684 (S2): the settings contract's acceptance checks, without a database:
// field-level Agent > Runtime > BuiltinDefaults merge, reset-to-inherited (null
// inherits), validation errors, and backward compatibility with rows written
// before the contract existed.

import (
	"encoding/json"
	"strings"
	"testing"
)

func ptr[T any](v T) *T { return &v }

func TestMergeSessionManagementPolicyFallsBackToBuiltins(t *testing.T) {
	effective := MergeSessionManagementPolicy(nil, nil)
	if got := *effective.Policy; got != SessionPolicyResumeWithinWindow {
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
}

func TestMergeSessionManagementPolicyAgentOverRuntime(t *testing.T) {
	runtimePolicy := &SessionManagementPolicy{
		CacheWritePolicy:     ptr(CacheWrite1h),
		ResumeMaxIdleMinutes: ptr(120),
		ContextCeilingTokens: ptr(int64(300000)),
	}
	agentPolicy := &SessionManagementPolicy{
		// Overrides only the resume window; everything else inherits.
		ResumeMaxIdleMinutes: ptr(15),
	}

	effective := MergeSessionManagementPolicy(agentPolicy, runtimePolicy)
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

// TestMergeSessionManagementPolicyNullResetsToInherited pins the reset-to-
// inherited gesture: a level that leaves a field unset (JSON null) takes the
// next level's value, it does not pin the default.
func TestMergeSessionManagementPolicyNullResetsToInherited(t *testing.T) {
	runtimePolicy := &SessionManagementPolicy{ResumeMaxIdleMinutes: ptr(30)}
	agentPolicy, err := ParseSessionManagementPolicy([]byte(`{"resume_max_idle_minutes":null,"policy":"always_new"}`))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	effective := MergeSessionManagementPolicy(agentPolicy, runtimePolicy)
	if got := *effective.ResumeMaxIdleMinutes; got != 30 {
		t.Errorf("null must inherit the runtime value: got %d, want 30", got)
	}
	if got := *effective.Policy; got != SessionPolicyAlwaysNew {
		t.Errorf("set field lost: policy = %q, want always_new", got)
	}
}

func TestParseSessionManagementPolicyLegacyRows(t *testing.T) {
	for _, raw := range []string{"", "  ", "null", "{}"} {
		policy, err := ParseSessionManagementPolicy([]byte(raw))
		if err != nil {
			t.Fatalf("%q: %v", raw, err)
		}
		if policy != nil {
			t.Fatalf("%q parsed to %+v, want nil (nothing set)", raw, policy)
		}
	}
	// A row written after S2 round-trips.
	original := &SessionManagementPolicy{Policy: ptr(SessionPolicyForkOnNewThread), ForkWhenWarm: ptr(true)}
	encoded, err := EncodeSessionManagementPolicy(original)
	if err != nil {
		t.Fatalf("encode: %v", err)
	}
	decoded, err := ParseSessionManagementPolicy(encoded)
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	if decoded == nil || *decoded.Policy != SessionPolicyForkOnNewThread || !*decoded.ForkWhenWarm {
		t.Fatalf("round trip = %+v", decoded)
	}
}

func TestParseSessionManagementPolicyRejectsUnknownFields(t *testing.T) {
	// A typo must fail loudly instead of silently inheriting: a silently
	// ignored key is a setting the operator thinks they changed.
	if _, err := ParseSessionManagementPolicy([]byte(`{"cache_write_ttl":"5m"}`)); err == nil {
		t.Fatal("unknown field accepted")
	}
}

func TestSessionManagementPolicyValidate(t *testing.T) {
	cases := []struct {
		name    string
		policy  SessionManagementPolicy
		wantErr string
	}{
		{name: "empty is legal", policy: SessionManagementPolicy{}},
		{
			name:   "all documented values",
			policy: SessionManagementPolicy{Policy: ptr(SessionPolicyForkOnNewThread), Scope: ptr(SessionPolicyScopeThread), CacheWritePolicy: ptr(CacheWrite5m), ResumeMaxIdleMinutes: ptr(0), ForkMaxIdleMinutes: ptr(0), ContextCeilingTokens: ptr(int64(264000)), AutoCompactTokens: ptr(int64(200000))},
		},
		{name: "unknown policy", policy: SessionManagementPolicy{Policy: ptr("sometimes")}, wantErr: "policy"},
		{name: "unknown scope", policy: SessionManagementPolicy{Scope: ptr("workspace")}, wantErr: "scope"},
		{name: "unknown cache write policy", policy: SessionManagementPolicy{CacheWritePolicy: ptr("10m")}, wantErr: "cache_write_policy"},
		{name: "negative resume window", policy: SessionManagementPolicy{ResumeMaxIdleMinutes: ptr(-1)}, wantErr: "resume_max_idle_minutes"},
		{name: "absurd resume window", policy: SessionManagementPolicy{ResumeMaxIdleMinutes: ptr(maxSessionIdleMinutes + 1)}, wantErr: "resume_max_idle_minutes"},
		{name: "zero ceiling", policy: SessionManagementPolicy{ContextCeilingTokens: ptr(int64(0))}, wantErr: "context_ceiling_tokens"},
		{name: "compaction above the ceiling", policy: SessionManagementPolicy{ContextCeilingTokens: ptr(int64(100000)), AutoCompactTokens: ptr(int64(200000))}, wantErr: "above context_ceiling_tokens"},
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
		policy SessionManagementPolicy
		want   int
	}{
		{name: "explicit bound wins", policy: SessionManagementPolicy{ForkMaxIdleMinutes: ptr(12)}, want: 12},
		{name: "default writes stay short", policy: SessionManagementPolicy{CacheWritePolicy: ptr(CacheWriteProviderDefault)}, want: 5},
		{name: "5m writes stay short", policy: SessionManagementPolicy{CacheWritePolicy: ptr(CacheWrite5m)}, want: 5},
		{name: "1h writes fork within the hour", policy: SessionManagementPolicy{CacheWritePolicy: ptr(CacheWrite1h)}, want: 60},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.policy.ResolvedForkMaxIdleMinutes(); got != tc.want {
				t.Fatalf("resolved = %d, want %d", got, tc.want)
			}
		})
	}
}

// TestSessionManagementPolicyJSONKeepsNullDistinct is the property the whole
// contract rests on: an unset field must survive as "absent", never as a zero
// value, or reset-to-inherited silently pins 0/"" at that level.
func TestSessionManagementPolicyJSONKeepsNullDistinct(t *testing.T) {
	policy := SessionManagementPolicy{ResumeMaxIdleMinutes: ptr(0)}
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

func TestSessionPolicyFromAgentConfig(t *testing.T) {
	// Every "nothing set here" shape reads as nil, so rows written before S2
	// keep inheriting without a migration backfill.
	for _, raw := range []string{"", "{}", "null", `{"other_setting":1}`} {
		policy, err := SessionPolicyFromAgentConfig([]byte(raw))
		if err != nil {
			t.Fatalf("%q: %v", raw, err)
		}
		if policy != nil {
			t.Fatalf("%q parsed to %+v, want nil", raw, policy)
		}
	}

	policy, err := SessionPolicyFromAgentConfig([]byte(`{"session_policy":{"cache_write_policy":"1h"},"other":true}`))
	if err != nil {
		t.Fatalf("read override: %v", err)
	}
	if policy == nil || policy.CacheWritePolicy == nil || *policy.CacheWritePolicy != CacheWrite1h {
		t.Fatalf("override = %+v, want cache_write_policy 1h", policy)
	}

	// A broken runtime_config must surface, not silently fall back.
	if _, err := SessionPolicyFromAgentConfig([]byte(`{"session_policy":`)); err == nil {
		t.Fatal("truncated runtime_config accepted")
	}
}
