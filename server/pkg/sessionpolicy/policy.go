// Package sessionpolicy is the typed session-management settings contract
// (M-684 S2).
//
// It lives in pkg/ rather than internal/service because three layers need the
// same types and must not disagree about them: the server writes and merges
// the settings, the daemon's session gate reads the resolved result, and the
// backends turn it into provider knobs. The daemon deliberately does not
// import internal/service (that package pulls the task service and the
// database), so the contract sits below both.
//
// A runtime holds the defaults for the harness it runs, an agent may override
// any single field, and anything neither sets falls back to the same built-ins
// S1 shipped with. There is deliberately no workspace-level layer (Owner
// decision 01a22cdb): runtimes differ too much across providers for one
// shared default to mean anything.
//
// Every field is a pointer so "absent/null" is distinguishable from a real
// value: null on an agent field inherits the runtime's, null on a runtime
// field falls back to the built-in. That is what makes reset-to-inherited
// possible without deleting the key.
package sessionpolicy

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// The values each enumerated field accepts.
const (
	PolicyAlwaysNew          = "always_new"
	PolicyResumeWithinWindow = "resume_within_window"
	PolicyForkOnNewThread    = "fork_on_new_thread"
	PolicyAlwaysResume       = "always_resume"

	ScopeIssue     = "issue"
	ScopeThread    = "thread"
	ScopeAutopilot = "autopilot"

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
	// DefaultForkMaxIdleMinutes is the built-in warmth bound for forking
	// (S3/M-669): the provider's short prompt-cache write window. It is
	// independent of DefaultResumeMaxIdleMinutes, and a 1h cache write
	// resolves to 60 through ResolvedForkMaxIdleMinutes.
	DefaultForkMaxIdleMinutes = 5

	// ClaudeAutoCompactWindowOffset converts an auto-compact trigger into the
	// CLAUDE_CODE_AUTO_COMPACT_WINDOW value that produces it. Claude Code
	// compacts at the configured window less a 20k output reserve and a
	// further 13k buffer (2.1.333: nxr=20000, Sze=13000), so a 200k trigger
	// needs a 233k window (M-666). Both numbers live here so the daemon
	// constant and the default policy cannot drift apart.
	ClaudeAutoCompactWindowOffset = 33000

	// maxSessionIdleMinutes bounds a resume/fork window: a month of "warm" is
	// not warmth, it is a misconfiguration.
	maxSessionIdleMinutes = 30 * 24 * 60
	// maxSessionTokens bounds the token fields so a typo cannot ask a harness
	// for an absurd window.
	maxSessionTokens = 10_000_000
)

// Context ceilings for model families whose catalog window is not
// advertised to the server (M-1008). Each is 85% of the family's window,
// leaving headroom for the follow-up turn's own tool calls: Gemini's 1M
// window, Codex's 400K window, and the 200K Claude window.
const (
	ModelCeilingGemini1M   = 850000
	ModelCeilingCodex      = 340000
	ModelCeilingClaude200K = 170000
)

// ModelDefaultContextCeiling is the context ceiling for a model when no
// explicit agent, tier or runtime ceiling is configured (M-1008). An
// advertised catalog window wins at 85%; otherwise the family default
// applies: gemini-* and *[1m]* models get the 1M ceiling, codex models get
// 340000, 200K Claude models get 170000, and anything unknown keeps the
// built-in ceiling. The provider participates because some harnesses run
// several families under one name (antigravity runs Gemini and Claude).
func ModelDefaultContextCeiling(provider, model string, catalogWindow int64) int64 {
	if catalogWindow > 0 {
		return catalogWindow * 85 / 100
	}
	provider = strings.ToLower(strings.TrimSpace(provider))
	model = strings.ToLower(strings.TrimSpace(model))
	// A provider/model id keeps only the model half for family matching.
	if i := strings.LastIndex(model, "/"); i >= 0 {
		model = model[i+1:]
	}
	switch {
	case strings.Contains(model, "[1m]"), strings.Contains(model, "gemini"):
		return ModelCeilingGemini1M
	case provider == "codex" || strings.Contains(model, "codex"):
		return ModelCeilingCodex
	case strings.Contains(model, "claude"):
		return ModelCeilingClaude200K
	default:
		return DefaultContextCeilingTokens
	}
}

// ResolveEffective merges the stored levels and then applies the M-1008
// precedence for the context ceiling alone: an explicit agent ceiling wins,
// then an explicit tier ceiling (tierCeiling, nil when the tier sets none),
// then an explicit runtime ceiling, then the model/catalog default. A
// genuine configured value such as 280000 is honored exactly — there is no
// sentinel. Every other field keeps Merge's Agent > Runtime > built-ins
// resolution, and auto-compact is re-clamped to the resolved ceiling.
func ResolveEffective(agent, runtime *Policy, tierCeiling *int64, provider, model string, catalogWindow int64) Policy {
	effective := Merge(agent, runtime)
	agentExplicit := agent != nil && agent.ContextCeilingTokens != nil
	runtimeExplicit := runtime != nil && runtime.ContextCeilingTokens != nil
	switch {
	case agentExplicit:
		// Merge already resolved the agent's ceiling.
	case tierCeiling != nil:
		ceiling := *tierCeiling
		effective.ContextCeilingTokens = &ceiling
	case runtimeExplicit:
		// Merge already resolved the runtime's ceiling.
	default:
		ceiling := ModelDefaultContextCeiling(provider, model, catalogWindow)
		effective.ContextCeilingTokens = &ceiling
	}
	if effective.ContextCeilingTokens != nil && effective.AutoCompactTokens != nil &&
		*effective.AutoCompactTokens > *effective.ContextCeilingTokens {
		ceiling := *effective.ContextCeilingTokens
		effective.AutoCompactTokens = &ceiling
	}
	return effective
}

// ClaudeAutoCompactWindow is the CLAUDE_CODE_AUTO_COMPACT_WINDOW value that
// makes Claude Code compact at trigger tokens.
func ClaudeAutoCompactWindow(trigger int64) int64 { return trigger + ClaudeAutoCompactWindowOffset }

// Policy is the resolved or stored session policy. Pointer fields carry
// inheritance: nil means "not set here".
type Policy struct {
	Policy *string `json:"policy,omitempty"`
	Scope  *string `json:"scope,omitempty"`
	// ContextPctRotate is the context-usage percentage (1..100) at which an
	// autopilot session rotates to a fresh one. Only meaningful for
	// scope=autopilot.
	ContextPctRotate *int `json:"context_pct_rotate,omitempty"`
	// MaxReuseTurns is the consecutive reuse count at which an autopilot
	// session rotates to a fresh one.
	MaxReuseTurns *int `json:"max_reuse_turns,omitempty"`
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

// Default returns the built-ins every field falls back to.
func Default() Policy {
	policy := PolicyResumeWithinWindow
	scope := ScopeIssue
	resume := DefaultResumeMaxIdleMinutes
	cacheWrite := CacheWriteProviderDefault
	ceiling := int64(DefaultContextCeilingTokens)
	autoCompact := int64(DefaultAutoCompactTokens)
	return Policy{
		Policy:               &policy,
		Scope:                &scope,
		ResumeMaxIdleMinutes: &resume,
		CacheWritePolicy:     &cacheWrite,
		ContextCeilingTokens: &ceiling,
		AutoCompactTokens:    &autoCompact,
	}
}

// Decode reads a stored or received policy. Empty, JSON null and an object
// with no fields all read as nil ("nothing set here"), which is how rows
// written before S2 behave.
//
// Unknown fields are ignored: a rolling deploy shares one database, so a row
// written by a newer server must not stop an older one from claiming work.
// The write path uses DecodeStrict to reject typos instead.
func Decode(raw []byte) (*Policy, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil, nil
	}
	var policy Policy
	if err := json.Unmarshal(trimmed, &policy); err != nil {
		return nil, fmt.Errorf("decode session policy: %w", err)
	}
	if policy.IsZero() {
		return nil, nil
	}
	return &policy, nil
}

// DecodeStrict is Decode for values a client just sent: an unknown key is a
// typo the caller must fix, not a field from a newer version.
func DecodeStrict(raw []byte) (*Policy, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil, nil
	}
	var policy Policy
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

// FromAgentConfig pulls the agent-level override out of
// agent.runtime_config, where it lives under the session_policy key. Absent,
// empty and JSON-null configs all read as nil (no override). An unreadable
// config is an error the caller must not paper over: silently running the
// runtime default would hide a broken override.
func FromAgentConfig(runtimeConfig []byte) (*Policy, error) {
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
	return Decode(config.SessionPolicy)
}

// ValidateAgentConfig is the write-side check for an agent's runtime_config:
// the session_policy sub-object must decode strictly and validate. The rest of
// runtime_config is the provider's business and is left untouched.
func ValidateAgentConfig(runtimeConfig []byte) error {
	trimmed := bytes.TrimSpace(runtimeConfig)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil
	}
	var config struct {
		SessionPolicy json.RawMessage `json:"session_policy"`
	}
	if err := json.Unmarshal(trimmed, &config); err != nil {
		return fmt.Errorf("decode runtime_config: %w", err)
	}
	policy, err := DecodeStrict(config.SessionPolicy)
	if err != nil {
		return err
	}
	if policy == nil {
		return nil
	}
	return policy.Validate()
}

// IsZero reports whether nothing at all is set.
func (p Policy) IsZero() bool {
	return p.Policy == nil && p.Scope == nil && p.ResumeMaxIdleMinutes == nil &&
		p.CacheWritePolicy == nil && p.ForkWhenWarm == nil && p.ForkMaxIdleMinutes == nil &&
		p.ContextCeilingTokens == nil && p.AutoCompactTokens == nil &&
		p.ContextPctRotate == nil && p.MaxReuseTurns == nil
}

// Merge resolves the effective policy field by field: Agent > Runtime >
// BuiltinDefaults. A nil field at one level falls through to the next, which
// is exactly the reset-to-inherited behaviour the settings UI needs.
//
// Two things happen after the field-level merge, because they are properties
// of the merged result rather than of either level:
//
//   - Auto-compact is clamped to the context ceiling. Validation runs per
//     level, so an agent that sets only a 150k ceiling over a runtime's 200k
//     auto-compact would otherwise keep compacting above the ceiling that is
//     supposed to fire first.
//   - ForkWhenWarm defaults to true only for fork_on_new_thread; every other
//     policy starts a new thread cold, and forking one would pay a full cache
//     write for history the thread never asked for.
func Merge(agent, runtime *Policy) Policy {
	effective := Default()
	if runtime != nil {
		effective = runtime.over(effective)
	}
	if agent != nil {
		effective = agent.over(effective)
	}
	if effective.ContextCeilingTokens != nil && effective.AutoCompactTokens != nil &&
		*effective.AutoCompactTokens > *effective.ContextCeilingTokens {
		ceiling := *effective.ContextCeilingTokens
		effective.AutoCompactTokens = &ceiling
	}
	if effective.ForkWhenWarm == nil {
		forkWhenWarm := effective.Policy != nil && *effective.Policy == PolicyForkOnNewThread
		effective.ForkWhenWarm = &forkWhenWarm
	}
	return effective
}

// over returns p with every unset field filled from base.
func (p Policy) over(base Policy) Policy {
	out := p
	if out.Policy == nil {
		out.Policy = base.Policy
	}
	if out.Scope == nil {
		out.Scope = base.Scope
	}
	if out.ContextPctRotate == nil {
		out.ContextPctRotate = base.ContextPctRotate
	}
	if out.MaxReuseTurns == nil {
		out.MaxReuseTurns = base.MaxReuseTurns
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
func (p Policy) ResolvedForkMaxIdleMinutes() int {
	if p.ForkMaxIdleMinutes != nil {
		return *p.ForkMaxIdleMinutes
	}
	if p.CacheWritePolicy != nil && *p.CacheWritePolicy == CacheWrite1h {
		return 60
	}
	return DefaultForkMaxIdleMinutes
}

// ThreadScope reports whether this policy keys sessions by comment thread
// (S3/M-669). An unset scope is the built-in issue-level key, so a policy
// written before S3 keeps resuming the issue's session.
func (p Policy) ThreadScope() bool {
	return p.Scope != nil && *p.Scope == ScopeThread
}

// AutopilotScope reports whether this policy reuses sessions across autopilot
// ticks (M-1208).
func (p Policy) AutopilotScope() bool {
	return p.Scope != nil && *p.Scope == ScopeAutopilot
}

// ContextPctRotateResolved returns the context-usage percentage at which an
// autopilot session rotates, defaulting to 50 when scope is autopilot and
// unset, else 100 (no rotation by context).
func (p Policy) ContextPctRotateResolved() int {
	if p.ContextPctRotate != nil {
		return *p.ContextPctRotate
	}
	if p.AutopilotScope() {
		return 50
	}
	return 100
}

// MaxReuseTurnsResolved returns the consecutive reuse count at which an
// autopilot session rotates, defaulting to 8 when scope is autopilot and
// unset.
func (p Policy) MaxReuseTurnsResolved() int {
	if p.MaxReuseTurns != nil {
		return *p.MaxReuseTurns
	}
	if p.AutopilotScope() {
		return 8
	}
	return 0
}

// ForkMaxIdle is ResolvedForkMaxIdleMinutes as a duration, so the daemon's
// warmth bound and the stored setting cannot drift apart.
func (p Policy) ForkMaxIdle() time.Duration {
	return time.Duration(p.ResolvedForkMaxIdleMinutes()) * time.Minute
}

// ResumeMaxIdle is ResumeMaxIdleMinutes as a duration. An unset value is the
// built-in, so callers never read a zero window they did not ask for.
func (p Policy) ResumeMaxIdle() time.Duration {
	if p.ResumeMaxIdleMinutes == nil {
		return time.Duration(DefaultResumeMaxIdleMinutes) * time.Minute
	}
	return time.Duration(*p.ResumeMaxIdleMinutes) * time.Minute
}

// ContextCeiling is ContextCeilingTokens, falling back to the built-in.
func (p Policy) ContextCeiling() int64 {
	if p.ContextCeilingTokens == nil {
		return DefaultContextCeilingTokens
	}
	return *p.ContextCeilingTokens
}

// AutoCompact is AutoCompactTokens, falling back to the built-in.
func (p Policy) AutoCompact() int64 {
	if p.AutoCompactTokens == nil {
		return DefaultAutoCompactTokens
	}
	return *p.AutoCompactTokens
}

// Validate rejects values the server cannot honour. It runs on the level being
// written (an agent override on its own, a runtime default on its own), never
// on the merged result, so a partial override stays legal.
func (p Policy) Validate() error {
	if p.Policy != nil {
		switch *p.Policy {
		case PolicyAlwaysNew, PolicyResumeWithinWindow, PolicyForkOnNewThread, PolicyAlwaysResume:
		default:
			return fmt.Errorf("session policy %q is not one of always_new, resume_within_window, fork_on_new_thread, always_resume", *p.Policy)
		}
	}
	if p.Scope != nil {
		switch *p.Scope {
		case ScopeIssue, ScopeThread, ScopeAutopilot:
		default:
			return fmt.Errorf("session scope %q is not one of issue, thread, autopilot", *p.Scope)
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
	if p.ContextPctRotate != nil && (*p.ContextPctRotate < 1 || *p.ContextPctRotate > 100) {
		return fmt.Errorf("context_pct_rotate %d is outside 1..100", *p.ContextPctRotate)
	}
	if p.MaxReuseTurns != nil && (*p.MaxReuseTurns < 1 || *p.MaxReuseTurns > 100) {
		return fmt.Errorf("max_reuse_turns %d is outside 1..100", *p.MaxReuseTurns)
	}
	// Compacting after the resume ceiling would keep resuming sessions that are
	// already over it: the ceiling would never fire.
	if p.ContextCeilingTokens != nil && p.AutoCompactTokens != nil && *p.AutoCompactTokens > *p.ContextCeilingTokens {
		return fmt.Errorf("auto_compact_tokens %d is above context_ceiling_tokens %d", *p.AutoCompactTokens, *p.ContextCeilingTokens)
	}
	return nil
}

// Encode is the write side of Decode: nil stores SQL NULL, a policy stores
// its JSON.
func Encode(p *Policy) ([]byte, error) {
	if p == nil || p.IsZero() {
		return nil, nil
	}
	if err := p.Validate(); err != nil {
		return nil, err
	}
	return json.Marshal(p)
}
