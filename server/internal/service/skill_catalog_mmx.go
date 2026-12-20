package service

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/multica-ai/multica/server/internal/featureflags"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// M-1071: read-only workspace skill catalog. It is deliberately separate from
// LoadAgentSkills: a deferred skill is NOT hydrated into the runtime's native
// skill dirs, but it stays discoverable and loadable on demand (Pi Codemode),
// with constant prompt overhead.
var ErrSkillCatalogNotFound = errors.New("skill not found in catalog")

// SkillCatalogEntry is the compact, body-free projection used by the discovery
// step. Revision is included so an agent that later edits a skill can pass it
// as --base-revision.
type SkillCatalogEntry struct {
	ID          string   `json:"id"`
	Name        string   `json:"name"`
	Description string   `json:"description,omitempty"`
	Revision    int64    `json:"revision"`
	Labels      []string `json:"labels,omitempty"`
}

// SkillCatalogData is the body-bearing projection used by the load step.
type SkillCatalogData struct {
	ID          string   `json:"id"`
	Name        string   `json:"name"`
	Description string   `json:"description,omitempty"`
	Revision    int64    `json:"revision"`
	Content     string   `json:"content"`
	Labels      []string `json:"labels,omitempty"`
	// File is populated only when the caller asks for a supporting file by
	// path. SKILL.md itself is the row's content column, never a file row.
	File *SkillCatalogFile `json:"file,omitempty"`
}

type SkillCatalogFile struct {
	Path    string `json:"path"`
	Content string `json:"content"`
}

// ListSkillCatalog returns a compact, body-free index of workspace skills.
// The query is a case-insensitive name/description substring; label is an
// exact case-insensitive label-name filter. Both filters are optional. The
// flag is off by default, and off returns an empty catalog rather than full
// injection, so no existing deployment changes behaviour.
func (s *TaskService) ListSkillCatalog(ctx context.Context, workspaceID pgtype.UUID, query, label string, limit int) ([]SkillCatalogEntry, error) {
	if !featureflags.MmxSkillTieredLoadingEnabled(ctx, s.FeatureFlags) {
		return []SkillCatalogEntry{}, nil
	}
	if limit <= 0 || limit > 50 {
		limit = 8
	}
	rows, err := s.Queries.MmxSearchSkillCatalog(ctx, db.MmxSearchSkillCatalogParams{
		WorkspaceID: workspaceID,
		Column2:     strings.TrimSpace(query),
		Limit:       int32(limit),
	})
	if err != nil {
		return nil, fmt.Errorf("search skill catalog: %w", err)
	}

	ids := make([]pgtype.UUID, 0, len(rows))
	for _, row := range rows {
		ids = append(ids, row.ID)
	}
	labelsByID := make(map[string][]string)
	if len(ids) > 0 {
		labeled, err := s.Queries.ListLabelsForSkills(ctx, db.ListLabelsForSkillsParams{
			SkillIds:    ids,
			WorkspaceID: workspaceID,
		})
		if err != nil {
			return nil, fmt.Errorf("list skill catalog labels: %w", err)
		}
		for _, l := range labeled {
			id := util.UUIDToString(l.SkillID)
			labelsByID[id] = append(labelsByID[id], l.Name)
		}
	}

	wantLabel := strings.ToLower(strings.TrimSpace(label))
	out := make([]SkillCatalogEntry, 0, len(rows))
	for _, row := range rows {
		id := util.UUIDToString(row.ID)
		labels := labelsByID[id]
		if labels == nil {
			labels = []string{}
		}
		if wantLabel != "" && !hasLabel(labels, wantLabel) {
			continue
		}
		out = append(out, SkillCatalogEntry{
			ID:          id,
			Name:        row.Name,
			Description: row.Description,
			Revision:    row.Revision,
			Labels:      labels,
		})
	}
	return out, nil
}

func hasLabel(labels []string, want string) bool {
	for _, name := range labels {
		if strings.EqualFold(name, want) {
			return true
		}
	}
	return false
}

// LoadSkillCatalog loads one skill by its workspace-unique name. Forgetting a
// skill that is not bound to this agent is intentional: the catalog is how a
// run reaches deferred skills. ErrSkillCatalogNotFound covers both an unknown
// name and a flag that is off, so callers cannot distinguish an absent surface
// from an absent skill by probing.
func (s *TaskService) LoadSkillCatalog(ctx context.Context, workspaceID pgtype.UUID, name, file string) (*SkillCatalogData, error) {
	if !featureflags.MmxSkillTieredLoadingEnabled(ctx, s.FeatureFlags) {
		return nil, ErrSkillCatalogNotFound
	}
	sk, err := s.Queries.GetSkillByWorkspaceAndName(ctx, db.GetSkillByWorkspaceAndNameParams{
		WorkspaceID: workspaceID,
		Name:        name,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrSkillCatalogNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("load skill from catalog: %w", err)
	}

	data := &SkillCatalogData{
		ID:          util.UUIDToString(sk.ID),
		Name:        sk.Name,
		Description: sk.Description,
		Revision:    sk.Revision,
		Content:     sk.Content,
		Labels:      []string{},
	}
	labeled, err := s.Queries.ListLabelsForSkills(ctx, db.ListLabelsForSkillsParams{
		SkillIds:    []pgtype.UUID{sk.ID},
		WorkspaceID: workspaceID,
	})
	if err != nil {
		return nil, fmt.Errorf("list skill catalog labels: %w", err)
	}
	for _, l := range labeled {
		data.Labels = append(data.Labels, l.Name)
	}

	if file != "" {
		f, err := s.Queries.MmxGetSkillFileByPath(ctx, db.MmxGetSkillFileByPathParams{
			SkillID: sk.ID,
			Path:    file,
		})
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrSkillCatalogNotFound
		}
		if err != nil {
			return nil, fmt.Errorf("load skill catalog file: %w", err)
		}
		data.File = &SkillCatalogFile{Path: f.Path, Content: f.Content}
	}
	return data, nil
}
