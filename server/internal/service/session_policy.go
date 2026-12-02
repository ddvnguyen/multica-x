package service

// M-684 (S2): the typed session-management settings contract.
//
// The S1 gate (session_start.go) runs on built-in constants today. This file
// makes those settings data: a runtime holds the defaults for the harness it
// runs, an agent may override any single field, and anything neither sets falls
// back to the same built-ins S1 shipped with. There is deliberately no
// workspace-level layer (Owner decision 01a22cdb): runtimes differ too much
// across providers for one shared default to mean anything.
//
// Every field is a pointer so "absent/null" is distinguishable from a real
// value: null on an agent field inherits the runtime's, null on a runtime field
// falls back to the built-in. That is what makes reset-to-inherited possible
// without deleting the key.

import (
	"bytes"
	"encoding/json"
	"fmt"
)

// The values each enumerated field accepts.
const (
	SessionPolicyAlwaysNew          = "always_new"
	SessionPolicyResumeWithinWindow = "resume_within_window"
	SessionPolicyForkOnNewThread    = "fork_on_new_thread"
	SessionPolicyAlwaysResume       = "always_resume"

	SessionPolicyScopeIssue  = "issue"
	SessionPolicyScopeThread = "thread"

	CacheWriteProviderDefault = "provider_default"
	CacheWrite5m              = "5m"
	CacheWrite1h              = "1h"
	CacheWriteOff             = "off"
)

// Built-in session-management defaults. The numbers repeat S1's constants
// (Owner decision 01a22817-b615) so an unset policy changes nothing.
const (
	DefaultResumeMaxIdleMinutes = 60
	DefaultContextCeilingTokens = 264000
	DefaultAutoCompactTokens    = 200000

	// maxSessionIdleMinutes bounds a resume/fork window: a month of "warm" is
	// not warmth, it is a misconfiguration.
	maxSessionIdleMinutes = 30 * 24 * 60
	// maxSessionTokens bounds the token fields so a typo cannot ask a harness
	// for an absurd window.
	maxSessionTokens = 10_000_000
)

// SessionManagementPolicy is the resolved or stored session policy. Pointer
// fields carry inheritance: nil means "not set here".
type SessionManagementPolicy struct {
	Policy *string `json:"policy,omitempty"`
	Scope  *string `json:"scope,omitempty"`
	// ResumeMaxIdleMinutes is how long an idle session may be resumed. 0 means
	// never resume unpinned. Independent of CacheWritePolicy.
	ResumeMaxIdleMinutes *int `json:"resume_max_idle_minutes,omitempty"`
	// CacheWritePolicy is the cache-write TTL the harness asks the provider
	// for. Independent of ResumeMaxIdleMinutes: a 5m write does not imply a 5m
	// resume cutoff.
	CacheWritePolicy *string `json:"cache_write_policy,omitempty"`
	ForkWhenWarm     *bool   `json:"fork_when_warm,omitempty"`
	// ForkMaxIdleMinutes is the strict warmth bound for forking. nil resolves
	// to the effective cache TTL (see ResolvedForkMaxIdleMinutes).
	ForkMaxIdleMinutes   *int   `json:"fork_max_idle_minutes,omitempty"`
	ContextCeilingTokens *int64 `json:"context_ceiling_tokens,omitempty"`
	AutoCompactTokens    *int64 `json:"auto_compact_tokens,omitempty"`
}

// DefaultSessionManagementPolicy returns the built-ins every field falls back
// to.
func DefaultSessionManagementPolicy() SessionManagementPolicy {
	policy := SessionPolicyResumeWithinWindow
	scope := SessionPolicyScopeIssue
	resume := DefaultResumeMaxIdleMinutes
	cacheWrite := CacheWriteProviderDefault
	ceiling := int64(DefaultContextCeilingTokens)
	autoCompact := int64(DefaultAutoCompactTokens)
	return SessionManagementPolicy{
		Policy:               &policy,
		Scope:                &scope,
		ResumeMaxIdleMinutes: &resume,
		CacheWritePolicy:     &cacheWrite,
		ContextCeilingTokens: &ceiling,
		AutoCompactTokens:    &autoCompact,
	}
}

// ParseSessionManagementPolicy decodes a stored policy. Empty, JSON null and a
// JSON object with no fields all read as nil ("nothing set here"), which is how
// rows written before S2 behave.
func ParseSessionManagementPolicy(raw []byte) (*SessionManagementPolicy, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil, nil
	}
	var policy SessionManagementPolicy
	decoder := json.NewDecoder(bytes.NewReader(trimmed))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&policy); err != nil {
		return nil, fmt.Errorf("decode session policy: %w", err)
	}
	if policy.IsZero() {
		return nil, nil
	}
	return &policy, nil
}

// SessionPolicyFromAgentConfig pulls the agent-level override out of
// agent.runtime_config, where it lives under the session_policy key. Absent,
// empty and JSON-null configs all read as nil (no override). An unreadable
// config is an error the caller must not paper over: silently running the
// runtime default would hide a broken override.
func SessionPolicyFromAgentConfig(runtimeConfig []byte) (*SessionManagementPolicy, error) {
	trimmed := bytes.TrimSpace(runtimeConfig)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) || bytes.Equal(trimmed, []byte("{}")) {
		return nil, nil
	}
	var config struct {
		SessionPolicy json.RawMessage `json:"session_policy"`
	}
	if err := json.Unmarshal(trimmed, &config); err != nil {
		return nil, fmt.Errorf("decode runtime_config: %w", err)
	}
	return ParseSessionManagementPolicy(config.SessionPolicy)
}

// IsZero reports whether nothing at all is set.
func (p SessionManagementPolicy) IsZero() bool {
	return p.Policy == nil && p.Scope == nil && p.ResumeMaxIdleMinutes == nil &&
		p.CacheWritePolicy == nil && p.ForkWhenWarm == nil && p.ForkMaxIdleMinutes == nil &&
		p.ContextCeilingTokens == nil && p.AutoCompactTokens == nil
}

// MergeSessionManagementPolicy resolves the effective policy field by field:
// Agent > Runtime > BuiltinDefaults. A nil field at one level falls through to
// the next, which is exactly the reset-to-inherited behaviour the settings UI
// needs.
func MergeSessionManagementPolicy(agent, runtime *SessionManagementPolicy) SessionManagementPolicy {
	effective := DefaultSessionManagementPolicy()
	if runtime != nil {
		effective = runtime.over(effective)
	}
	if agent != nil {
		effective = agent.over(effective)
	}
	return effective
}

// over returns p with every unset field filled from base.
func (p SessionManagementPolicy) over(base SessionManagementPolicy) SessionManagementPolicy {
	out := p
	if out.Policy == nil {
		out.Policy = base.Policy
	}
	if out.Scope == nil {
		out.Scope = base.Scope
	}
	if out.ResumeMaxIdleMinutes == nil {
		out.ResumeMaxIdleMinutes = base.ResumeMaxIdleMinutes
	}
	if out.CacheWritePolicy == nil {
		out.CacheWritePolicy = base.CacheWritePolicy
	}
	if out.ForkWhenWarm == nil {
		out.ForkWhenWarm = base.ForkWhenWarm
	}
	if out.ForkMaxIdleMinutes == nil {
		out.ForkMaxIdleMinutes = base.ForkMaxIdleMinutes
	}
	if out.ContextCeilingTokens == nil {
		out.ContextCeilingTokens = base.ContextCeilingTokens
	}
	if out.AutoCompactTokens == nil {
		out.AutoCompactTokens = base.AutoCompactTokens
	}
	return out
}

// ResolvedForkMaxIdleMinutes is the warmth bound forking uses. An unset bound
// follows the effective cache-write TTL: 60 minutes when the harness asks for a
// 1h write, 5 minutes otherwise (provider_default and 5m both leave the
// provider's short window in place). A set bound always wins.
func (p SessionManagementPolicy) ResolvedForkMaxIdleMinutes() int {
	if p.ForkMaxIdleMinutes != nil {
		return *p.ForkMaxIdleMinutes
	}
	if p.CacheWritePolicy != nil && *p.CacheWritePolicy == CacheWrite1h {
		return 60
	}
	return 5
}

// Validate rejects values the server cannot honour. It runs on the level being
// written (an agent override on its own, a runtime default on its own), never
// on the merged result, so a partial override stays legal.
func (p SessionManagementPolicy) Validate() error {
	if p.Policy != nil {
		switch *p.Policy {
		case SessionPolicyAlwaysNew, SessionPolicyResumeWithinWindow, SessionPolicyForkOnNewThread, SessionPolicyAlwaysResume:
		default:
			return fmt.Errorf("session policy %q is not one of always_new, resume_within_window, fork_on_new_thread, always_resume", *p.Policy)
		}
	}
	if p.Scope != nil {
		switch *p.Scope {
		case SessionPolicyScopeIssue, SessionPolicyScopeThread:
		default:
			return fmt.Errorf("session scope %q is not one of issue, thread", *p.Scope)
		}
	}
	if p.ResumeMaxIdleMinutes != nil && (*p.ResumeMaxIdleMinutes < 0 || *p.ResumeMaxIdleMinutes > maxSessionIdleMinutes) {
		return fmt.Errorf("resume_max_idle_minutes %d is outside 0..%d", *p.ResumeMaxIdleMinutes, maxSessionIdleMinutes)
	}
	if p.CacheWritePolicy != nil {
		switch *p.CacheWritePolicy {
		case CacheWriteProviderDefault, CacheWrite5m, CacheWrite1h, CacheWriteOff:
		default:
			return fmt.Errorf("cache_write_policy %q is not one of provider_default, 5m, 1h, off", *p.CacheWritePolicy)
		}
	}
	if p.ForkMaxIdleMinutes != nil && (*p.ForkMaxIdleMinutes < 0 || *p.ForkMaxIdleMinutes > maxSessionIdleMinutes) {
		return fmt.Errorf("fork_max_idle_minutes %d is outside 0..%d", *p.ForkMaxIdleMinutes, maxSessionIdleMinutes)
	}
	if p.ContextCeilingTokens != nil && (*p.ContextCeilingTokens <= 0 || *p.ContextCeilingTokens > maxSessionTokens) {
		return fmt.Errorf("context_ceiling_tokens %d is outside 1..%d", *p.ContextCeilingTokens, maxSessionTokens)
	}
	if p.AutoCompactTokens != nil && (*p.AutoCompactTokens <= 0 || *p.AutoCompactTokens > maxSessionTokens) {
		return fmt.Errorf("auto_compact_tokens %d is outside 1..%d", *p.AutoCompactTokens, maxSessionTokens)
	}
	// Compacting after the resume ceiling would keep resuming sessions that are
	// already over it: the ceiling would never fire.
	if p.ContextCeilingTokens != nil && p.AutoCompactTokens != nil && *p.AutoCompactTokens > *p.ContextCeilingTokens {
		return fmt.Errorf("auto_compact_tokens %d is above context_ceiling_tokens %d", *p.AutoCompactTokens, *p.ContextCeilingTokens)
	}
	return nil
}

// EncodeSessionManagementPolicy is the write side of ParseSessionManagementPolicy:
// nil stores SQL NULL, a policy stores its JSON.
func EncodeSessionManagementPolicy(p *SessionManagementPolicy) ([]byte, error) {
	if p == nil || p.IsZero() {
		return nil, nil
	}
	if err := p.Validate(); err != nil {
		return nil, err
	}
	return json.Marshal(p)
}
