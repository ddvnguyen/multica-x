package service

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// M-423: planning writes difficulty. The two definition names the resolver
// reads; created on demand by ensureDifficultyPropertiesTx.
var difficultyPropertyNames = []string{"important_level", "complexity"}

// difficultyMaxLevel is the top of each difficulty axis: Scope
// (important_level) runs 1..5, Complexity runs 1..10.
var difficultyMaxLevel = map[string]int{
	"important_level": 5,
	"complexity":      10,
}

// difficultySelectOption is one labelled selector option for a difficulty
// definition. IDs are server-assigned UUIDs so option renames never touch
// issue rows; the level is the option's 1-based position.
type difficultySelectOption struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Color string `json:"color"`
}

// difficultySelectOptions is the canonical option metadata for the
// difficulty selectors (M-902): the migration writes these same
// names/colors, so option indexes agree across workspaces.
var difficultySelectOptions = map[string][]difficultySelectOption{
	"important_level": {
		{Name: "Small(1)", Color: "#94a3b8"},
		{Name: "Wide(2)", Color: "#38bdf8"},
		{Name: "Project(3)", Color: "#f59e0b"},
		{Name: "Multiple(4)", Color: "#f97316"},
		{Name: "System(5)", Color: "#ef4444"},
	},
	"complexity": {
		{Name: "Low-1", Color: "#4ade80"},
		{Name: "Low-2", Color: "#22c55e"},
		{Name: "Low-3", Color: "#16a34a"},
		{Name: "Normal-4", Color: "#38bdf8"},
		{Name: "Normal-5", Color: "#0ea5e9"},
		{Name: "Normal-6", Color: "#0284c7"},
		{Name: "High-7", Color: "#f59e0b"},
		{Name: "High-8", Color: "#f97316"},
		{Name: "Extreme-9", Color: "#ef4444"},
		{Name: "Extreme-10", Color: "#b91c1c"},
	},
}

// difficultySelectConfig marshals the canonical options for name with fresh
// server-assigned option IDs.
func difficultySelectConfig(name string) ([]byte, error) {
	opts := make([]difficultySelectOption, 0, len(difficultySelectOptions[name]))
	for _, o := range difficultySelectOptions[name] {
		o.ID = uuid.NewString()
		opts = append(opts, o)
	}
	return json.Marshal(map[string]any{"options": opts})
}

// ensureDifficultyPropertiesTx runs inside the plan-approve transaction: it
// ensures active select-typed definitions for important_level/complexity in
// the workspace (creating them when absent), then defaults the issue's
// missing or invalid values to 1. Human-set values are never touched.
// Definition choice is deterministic: active, workspace-scoped, number or
// select type (legacy number defs predate the M-902 migration), 1
// case-insensitive name match; on duplicates the lowest property-UUID
// (lexicographic) wins — the same rule difficultyFromProperties applies at
// resolve time, so writer and reader agree even with renames/duplicates.
func ensureDifficultyPropertiesTx(ctx context.Context, qtx *db.Queries, workspaceID, issueID pgtype.UUID) error {
	defs, err := qtx.ListIssueProperties(ctx, db.ListIssuePropertiesParams{
		WorkspaceID:     workspaceID,
		IncludeArchived: false,
	})
	if err != nil {
		return err
	}
	byName := map[string]db.IssueProperty{}
	for _, d := range defs {
		if d.ArchivedAt.Valid || (d.Type != "number" && d.Type != "select") {
			continue
		}
		key := strings.ToLower(strings.TrimSpace(d.Name))
		if key != "important_level" && key != "complexity" {
			continue
		}
		if prev, ok := byName[key]; !ok || util.UUIDToString(d.ID) < util.UUIDToString(prev.ID) {
			byName[key] = d
		}
	}
	issue, err := qtx.GetIssue(ctx, issueID)
	if err != nil {
		return err
	}
	var bag map[string]json.RawMessage
	if len(issue.Properties) > 0 {
		if err := json.Unmarshal(issue.Properties, &bag); err != nil {
			bag = map[string]json.RawMessage{}
		}
	}
	if bag == nil {
		bag = map[string]json.RawMessage{}
	}
	for _, name := range difficultyPropertyNames {
		def, ok := byName[name]
		if !ok {
			cfg, err := difficultySelectConfig(name)
			if err != nil {
				return err
			}
			made, err := qtx.CreateIssueProperty(ctx, db.CreateIssuePropertyParams{
				WorkspaceID: workspaceID,
				Name:        name,
				Type:        "select",
				Description: "M-423 difficulty; set during planning, raises the tier quality floor.",
				Config:      cfg,
			})
			if err != nil {
				return err
			}
			def = made
			byName[name] = def
		}
		key := util.UUIDToString(def.ID)
		// Default only missing or invalid values (M-661): a human-set value
		// is valid and must survive plan approval, per the function comment.
		// M-888: the importance default follows issue.priority (urgent 5,
		// high 4, medium 2, low/none 1) instead of a flat 1, so a planned
		// high-priority card carries a real difficulty; complexity keeps 1
		// until planning/triage sets it.
		if _, ok := difficultyLevelFromStored(bag[key], def); !ok {
			defaultLevel := 1
			if name == "important_level" {
				defaultLevel = tierDifficultyFromPriority(issue.Priority)
			}
			value, err := difficultyStoredValue(def, defaultLevel)
			if err != nil {
				return err
			}
			if _, err := qtx.SetIssuePropertyValue(ctx, db.SetIssuePropertyValueParams{
				Key:         key,
				Value:       value,
				ID:          issueID,
				WorkspaceID: workspaceID,
			}); err != nil {
				return err
			}
			bag[key] = json.RawMessage(value)
		}
	}
	return nil
}

// difficultyStoredValue encodes a 1-based level in the definition's native
// form: the option ID string for select defs, a JSON number for legacy
// number defs.
func difficultyStoredValue(def db.IssueProperty, level int) ([]byte, error) {
	if def.Type == "select" {
		opts, err := parseDifficultySelectOptions(def.Config)
		if err != nil {
			return nil, err
		}
		if level < 1 || level > len(opts) {
			level = 1
		}
		return json.Marshal(opts[level-1].ID)
	}
	return []byte(strconv.Itoa(level)), nil
}

// difficultyLevelFromStored resolves a stored property-bag value to its
// 1-based level. Select values are option IDs (matched by ID, then by
// option name); legacy JSON numbers are accepted on either def type so
// pre-migration rows keep resolving.
func difficultyLevelFromStored(raw json.RawMessage, def db.IssueProperty) (int, bool) {
	max := difficultyMaxLevel[strings.ToLower(strings.TrimSpace(def.Name))]
	if max == 0 {
		max = 5
	}
	if def.Type == "select" {
		if len(raw) > 0 {
			var s string
			if err := json.Unmarshal(raw, &s); err == nil {
				if opts, err := parseDifficultySelectOptions(def.Config); err == nil {
					for i, o := range opts {
						if s == o.ID || strings.EqualFold(s, o.Name) {
							return i + 1, true
						}
					}
				}
			}
		}
		// Fall through to the legacy number form: rows the migration
		// could not map keep their numeric value.
	}
	if len(raw) == 0 {
		return 1, false
	}
	var f float64
	if err := json.Unmarshal(raw, &f); err != nil {
		return 1, false
	}
	if f != float64(int(f)) || f < 1 || f > float64(max) {
		return 1, false
	}
	return int(f), true
}

// parseDifficultySelectOptions reads the select option list from a
// definition's config JSON.
func parseDifficultySelectOptions(config []byte) ([]difficultySelectOption, error) {
	var cfg struct {
		Options []difficultySelectOption `json:"options"`
	}
	if err := json.Unmarshal(config, &cfg); err != nil {
		return nil, err
	}
	return cfg.Options, nil
}
