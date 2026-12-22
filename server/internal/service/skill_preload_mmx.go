package service

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/featureflags"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// mmxDeferredSkillHint is the one-line index cue that keeps deferred skills
// discoverable without paying for their frontmatter on every run. It is
// appended to the claim instructions only when the flag is on and at least
// one workspace skill was not hydrated.
const mmxDeferredSkillHintTemplate = "## Workspace skills (on demand)\n" +
	"%d workspace skills are not preloaded for this run. Discover them with " +
	"`multica skill catalog search \"<query>\" --output json` and load only what " +
	"the current step needs with `multica skill catalog load <name> --output json` " +
	"(DSH: `skill({ query })` / `skill({ name })`). A skill absent from the " +
	"preload dir is not unavailable."

// LoadAgentSkillsWithTieredLoading loads skills for an agent, filtering out
// deferred skills when the tiered loading feature flag is enabled. Returns the
// filtered (preload) skills and a count of how many deferred skills were
// excluded. When the flag is off every skill is returned with a zero count,
// preserving legacy behaviour.
func (s *TaskService) LoadAgentSkillsWithTieredLoading(ctx context.Context, agentID pgtype.UUID) ([]AgentSkillData, int, error) {
	allSkills, err := s.LoadAgentSkills(ctx, agentID)
	if err != nil {
		return nil, 0, err
	}

	if !featureflags.MmxSkillTieredLoadingEnabled(ctx, s.FeatureFlags) {
		return allSkills, 0, nil
	}

	loadModes, err := s.loadSkillLoadModes(ctx, agentID)
	if err != nil {
		// On error, fall back to legacy behaviour (return all skills).
		return allSkills, 0, nil
	}

	var preloadSkills []AgentSkillData
	deferredCount := 0
	for _, skill := range allSkills {
		loadMode, exists := loadModes[skill.ID]
		if !exists || loadMode == "preload" {
			preloadSkills = append(preloadSkills, skill)
		} else if loadMode == "deferred" {
			deferredCount++
		}
	}
	if preloadSkills == nil {
		preloadSkills = []AgentSkillData{}
	}
	return preloadSkills, deferredCount, nil
}

// loadSkillLoadModes retrieves the load mode configuration for an agent's skills
// from the MMX-owned table. Returns a map of skill ID (string) -> load mode.
// Skills without an explicit row default to 'preload'.
func (s *TaskService) loadSkillLoadModes(ctx context.Context, agentID pgtype.UUID) (map[string]string, error) {
	rows, err := s.Queries.ListSkillLoadModesByAgent(ctx, agentID)
	if err != nil {
		return nil, err
	}
	out := make(map[string]string, len(rows))
	for _, row := range rows {
		out[row.SkillID.String()] = row.LoadMode
	}
	return out, nil
}

// MmxDeferredSkillHint returns the compact on-demand pointer for a claim. It
// is best-effort: a read failure or a missing count yields no hint, never a
// failed claim. hydrated is the number of workspace skills actually sent to
// this run (before built-ins), so deferred = all workspace skills - hydrated.
func (s *TaskService) MmxDeferredSkillHint(ctx context.Context, workspaceID pgtype.UUID, hydrated int) string {
	if !featureflags.MmxSkillTieredLoadingEnabled(ctx, s.FeatureFlags) || s.Queries == nil {
		return ""
	}
	total, err := s.Queries.MmxCountWorkspaceSkills(ctx, workspaceID)
	if err != nil {
		return ""
	}
	deferred := int(total) - hydrated
	if deferred <= 0 {
		return ""
	}
	return fmt.Sprintf(mmxDeferredSkillHintTemplate, deferred)
}

// filterDeferredDBSkills is the db.Skill-level helper used by the composed
// skill loaders. It drops deferred skills when the feature flag is on and
// returns the surviving skills plus the deferred count.
func (s *TaskService) filterDeferredDBSkills(ctx context.Context, agentIDs []pgtype.UUID, skills []db.Skill) ([]db.Skill, int) {
	if !featureflags.MmxSkillTieredLoadingEnabled(ctx, s.FeatureFlags) {
		return skills, 0
	}

	deferred := make(map[string]struct{})
	for _, agentID := range agentIDs {
		modes, err := s.loadSkillLoadModes(ctx, agentID)
		if err != nil {
			continue
		}
		for id, mode := range modes {
			if mode == "deferred" {
				deferred[id] = struct{}{}
			}
		}
	}
	if len(deferred) == 0 {
		return skills, 0
	}

	var kept []db.Skill
	count := 0
	for _, sk := range skills {
		if _, ok := deferred[sk.ID.String()]; ok {
			count++
			continue
		}
		kept = append(kept, sk)
	}
	if kept == nil {
		kept = []db.Skill{}
	}
	return kept, count
}
