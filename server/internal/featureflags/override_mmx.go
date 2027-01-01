package featureflags

import (
	"context"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/multica-ai/multica/server/pkg/featureflag"
)

// MmxFlagMeta describes a single mmx_* feature flag surfaced in
// Settings → Features & Releases (M-1312).
type MmxFlagMeta struct {
	Key            string `json:"key"`
	Name           string `json:"name"`
	Description    string `json:"description"`
	DefaultEnabled bool   `json:"default_enabled"`
	EnvVar         string `json:"env_var"`
	FrontendPublic bool   `json:"frontend_public"`
}

// mmxFlagCatalog is the authoritative ordered list of all mmx_* feature flags.
var mmxFlagCatalog = []MmxFlagMeta{
	{
		Key:            MmxTiers,
		Name:           "Model Tiers",
		Description:    "Tier picker, auto-tier routing, and role-to-tier assignment surfaces.",
		DefaultEnabled: true,
		EnvVar:         "FF_MMX_TIERS",
		FrontendPublic: true,
	},
	{
		Key:            MmxSessionPolicy,
		Name:           "Session Policy",
		Description:    "Agent runtime session reuse and warm-resume policy controls.",
		DefaultEnabled: true,
		EnvVar:         "FF_MMX_SESSION_POLICY",
		FrontendPublic: true,
	},
	{
		Key:            MmxAskPlan,
		Name:           "Ask & Plan",
		Description:    "Native human-in-the-loop question cards and structured plan review.",
		DefaultEnabled: true,
		EnvVar:         "FF_MMX_ASK_PLAN",
		FrontendPublic: true,
	},
	{
		Key:            MmxDecisions,
		Name:           "Decisions",
		Description:    "Issue and project decision records with audit trail.",
		DefaultEnabled: true,
		EnvVar:         "FF_MMX_DECISIONS",
		FrontendPublic: true,
	},
	{
		Key:            MmxThreads,
		Name:           "Threads",
		Description:    "Issue-backed workspace and project coordination threads.",
		DefaultEnabled: true,
		EnvVar:         "FF_MMX_THREADS",
		FrontendPublic: true,
	},
	{
		Key:            MmxSharedConfig,
		Name:           "Shared Runtime Config",
		Description:    "Share custom runtimes across workspaces on the same host machine.",
		DefaultEnabled: true,
		EnvVar:         "FF_MMX_SHARED_CONFIG",
		FrontendPublic: true,
	},
	{
		Key:            MmxContextSummary,
		Name:           "Context Summary",
		Description:    "Two-layer Postgres digest for compacting long issue context.",
		DefaultEnabled: true,
		EnvVar:         "FF_MMX_CONTEXT_SUMMARY",
		FrontendPublic: false,
	},
	{
		Key:            MmxSkillTieredLoading,
		Name:           "Skill Tiered Loading",
		Description:    "Split preload vs. on-demand deferred skills and catalog API.",
		DefaultEnabled: true,
		EnvVar:         "FF_MMX_SKILL_TIERED_LOADING",
		FrontendPublic: false,
	},
	{
		Key:            MmxRunScoring,
		Name:           "Run Scoring & Telemetry",
		Description:    "Per-run task intake telemetry and quality scoring pipeline.",
		DefaultEnabled: true,
		EnvVar:         "FF_MMX_RUN_SCORING",
		FrontendPublic: false,
	},
	{
		Key:            MmxOrchestratorWake,
		Name:           "Orchestrator Wake Guard",
		Description:    "Batched Orchestrator wake tool and Orchestrator-only wakeup target guard.",
		DefaultEnabled: true,
		EnvVar:         "FF_MMX_ORCHESTRATOR_WAKE",
		FrontendPublic: false,
	},
}

var mmxFlagCatalogIndex = func() map[string]MmxFlagMeta {
	idx := make(map[string]MmxFlagMeta, len(mmxFlagCatalog))
	for _, m := range mmxFlagCatalog {
		idx[m.Key] = m
	}
	return idx
}()

// AllMmxFlags returns a copy of the ordered mmx_* flag catalog.
func AllMmxFlags() []MmxFlagMeta {
	out := make([]MmxFlagMeta, len(mmxFlagCatalog))
	copy(out, mmxFlagCatalog)
	return out
}

// LookupMmxFlagMeta looks up metadata for a known mmx_* flag key.
func LookupMmxFlagMeta(key string) (MmxFlagMeta, bool) {
	m, ok := mmxFlagCatalogIndex[key]
	return m, ok
}

// MmxOverrideRecord represents a persisted row in mmx_feature_flag_override.
type MmxOverrideRecord struct {
	FlagKey   string
	Enabled   bool
	UpdatedBy string
	UpdatedAt time.Time
}

// MmxFlagState is the evaluated live state returned by the Owner API.
type MmxFlagState struct {
	Key              string     `json:"key"`
	Name             string     `json:"name"`
	Description      string     `json:"description"`
	EnvVar           string     `json:"env_var"`
	DefaultEnabled   bool       `json:"default_enabled"`
	FrontendPublic   bool       `json:"frontend_public"`
	EnvKillSwitch    bool       `json:"env_kill_switch"`
	DBOverride       *bool      `json:"db_override"`
	EffectiveEnabled bool       `json:"effective_enabled"`
	Source           string     `json:"source"`
	UpdatedBy        string     `json:"updated_by,omitempty"`
	UpdatedAt        *time.Time `json:"updated_at,omitempty"`
}

// MmxOverrideProvider wraps a base featureflag.Provider with live DB-backed
// overrides for mmx_* flags. Evaluation order for known mmx_* flags:
//  1. env kill-switch (FF_MMX_*=false/off/0/no/"") -> forced OFF
//  2. DB override (mmx_feature_flag_override)      -> enabled/disabled
//  3. base provider (YAML rules / env true)        -> delegated
//  4. caller's code default (true)
type MmxOverrideProvider struct {
	base      featureflag.Provider
	lookupEnv func(string) (string, bool)

	mu        sync.RWMutex
	overrides map[string]MmxOverrideRecord
}

// NewMmxOverrideProvider constructs an override provider wrapping base.
func NewMmxOverrideProvider(base featureflag.Provider) *MmxOverrideProvider {
	return &MmxOverrideProvider{
		base:      base,
		lookupEnv: os.LookupEnv,
		overrides: make(map[string]MmxOverrideRecord),
	}
}

// Name implements featureflag.Provider.
func (*MmxOverrideProvider) Name() string { return "mmx_override" }

func (p *MmxOverrideProvider) isEnvKillSwitchLocked(meta MmxFlagMeta) bool {
	get := p.lookupEnv
	if get == nil {
		get = os.LookupEnv
	}
	raw, present := get(meta.EnvVar)
	if !present {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "false", "off", "0", "no":
		return true
	default:
		return false
	}
}

// IsEnvKillSwitch reports whether FF_MMX_* is explicitly set to disable key.
func (p *MmxOverrideProvider) IsEnvKillSwitch(key string) bool {
	if p == nil {
		return false
	}
	meta, ok := LookupMmxFlagMeta(key)
	if !ok {
		return false
	}
	return p.isEnvKillSwitchLocked(meta)
}

// Lookup implements featureflag.Provider.
func (p *MmxOverrideProvider) Lookup(ctx context.Context, key string) (featureflag.Decision, bool) {
	if p == nil {
		return featureflag.Decision{}, false
	}
	if meta, ok := LookupMmxFlagMeta(key); ok {
		if p.isEnvKillSwitchLocked(meta) {
			return featureflag.Decision{
				Key:     key,
				Enabled: false,
				Variant: "off",
				Reason:  featureflag.ReasonStatic,
				Source:  "env_kill_switch",
			}, true
		}
		p.mu.RLock()
		rec, hasOverride := p.overrides[key]
		p.mu.RUnlock()
		if hasOverride {
			variant := "off"
			if rec.Enabled {
				variant = "on"
			}
			return featureflag.Decision{
				Key:     key,
				Enabled: rec.Enabled,
				Variant: variant,
				Reason:  featureflag.ReasonStatic,
				Source:  "db_override",
			}, true
		}
	}
	if p.base == nil {
		return featureflag.Decision{}, false
	}
	return p.base.Lookup(ctx, key)
}

// Set atomically stores or replaces the in-memory DB override for rec.FlagKey.
func (p *MmxOverrideProvider) Set(rec MmxOverrideRecord) {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.overrides == nil {
		p.overrides = make(map[string]MmxOverrideRecord)
	}
	p.overrides[rec.FlagKey] = rec
}

// Delete removes the in-memory DB override for key.
func (p *MmxOverrideProvider) Delete(key string) {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	delete(p.overrides, key)
}

// ReplaceAll atomically replaces all cached DB overrides.
func (p *MmxOverrideProvider) ReplaceAll(records []MmxOverrideRecord) {
	if p == nil {
		return
	}
	next := make(map[string]MmxOverrideRecord, len(records))
	for _, r := range records {
		if _, ok := LookupMmxFlagMeta(r.FlagKey); ok {
			next[r.FlagKey] = r
		}
	}
	p.mu.Lock()
	p.overrides = next
	p.mu.Unlock()
}

// Snapshot returns a copy of all active in-memory DB overrides.
func (p *MmxOverrideProvider) Snapshot() map[string]MmxOverrideRecord {
	if p == nil {
		return nil
	}
	p.mu.RLock()
	defer p.mu.RUnlock()
	out := make(map[string]MmxOverrideRecord, len(p.overrides))
	for k, v := range p.overrides {
		out[k] = v
	}
	return out
}

// WrapServiceWithMmxOverrides returns a new featureflag.Service whose provider
// wraps base's provider in an MmxOverrideProvider.
func WrapServiceWithMmxOverrides(base *featureflag.Service) (*featureflag.Service, *MmxOverrideProvider) {
	var baseProvider featureflag.Provider
	if base != nil {
		baseProvider = base.Provider()
	}
	override := NewMmxOverrideProvider(baseProvider)
	return featureflag.NewService(override), override
}

// UnwrapMmxOverrideProvider extracts the MmxOverrideProvider from svc if wired.
func UnwrapMmxOverrideProvider(svc *featureflag.Service) *MmxOverrideProvider {
	if svc == nil {
		return nil
	}
	p := svc.Provider()
	if ov, ok := p.(*MmxOverrideProvider); ok {
		return ov
	}
	if cp, ok := p.(*featureflag.ChainProvider); ok {
		for _, inner := range cp.Providers() {
			if ov, ok := inner.(*MmxOverrideProvider); ok {
				return ov
			}
		}
	}
	return nil
}

// BuildMmxFlagStates builds the complete live state list for all mmx_* flags.
func BuildMmxFlagStates(ctx context.Context, svc *featureflag.Service) []MmxFlagState {
	ov := UnwrapMmxOverrideProvider(svc)
	overrides := map[string]MmxOverrideRecord(nil)
	if ov != nil {
		overrides = ov.Snapshot()
	}
	out := make([]MmxFlagState, 0, len(mmxFlagCatalog))
	for _, meta := range mmxFlagCatalog {
		envKilled := ov != nil && ov.IsEnvKillSwitch(meta.Key)
		var dbOverride *bool
		var updatedBy string
		var updatedAt *time.Time
		if rec, ok := overrides[meta.Key]; ok {
			val := rec.Enabled
			dbOverride = &val
			updatedBy = rec.UpdatedBy
			if !rec.UpdatedAt.IsZero() {
				ts := rec.UpdatedAt.UTC()
				updatedAt = &ts
			}
		}
		decision := svc.Decision(ctx, meta.Key, meta.DefaultEnabled)
		source := decision.Source
		if source == "" {
			source = "default"
		}
		out = append(out, MmxFlagState{
			Key:              meta.Key,
			Name:             meta.Name,
			Description:      meta.Description,
			EnvVar:           meta.EnvVar,
			DefaultEnabled:   meta.DefaultEnabled,
			FrontendPublic:   meta.FrontendPublic,
			EnvKillSwitch:    envKilled,
			DBOverride:       dbOverride,
			EffectiveEnabled: decision.Enabled,
			Source:           source,
			UpdatedBy:        updatedBy,
			UpdatedAt:        updatedAt,
		})
	}
	return out
}
