package service

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/multica-ai/multica/server/internal/featureflags"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/featureflag"
)

// M-1071: the tiered-loading tests use a canned DBTX (the same sliceRows
// fixture as task_agent_skills_test.go) so the preload/deferred decision is
// tested without a live Postgres. The flag is off by default everywhere, so
// every "on" case below sets it explicitly.
func mmxSkillFlag(enabled bool) *featureflag.Service {
	provider := featureflag.NewStaticProvider()
	provider.Set(featureflags.MmxSkillTieredLoading, featureflag.Rule{Default: enabled})
	return featureflag.NewService(provider)
}

type mmxSkillDBTX struct {
	skills    [][]any
	files     [][]any
	loadModes [][]any
	catalog   [][]any
	labels    [][]any
	count     int32
	oneRow    []any
}

func (d *mmxSkillDBTX) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	return pgconn.NewCommandTag(""), nil
}

func (d *mmxSkillDBTX) Query(_ context.Context, sql string, _ ...any) (pgx.Rows, error) {
	switch {
	case strings.Contains(sql, "ListSkillLoadModesByAgent"):
		return &sliceRows{rows: d.loadModes}, nil
	case strings.Contains(sql, "ListSkillFilesBySkillIDs"):
		return &sliceRows{rows: d.files}, nil
	case strings.Contains(sql, "ListAgentSkills"):
		return &sliceRows{rows: d.skills}, nil
	case strings.Contains(sql, "MmxSearchSkillCatalog"):
		return &sliceRows{rows: d.catalog}, nil
	case strings.Contains(sql, "ListLabelsForSkills"):
		return &sliceRows{rows: d.labels}, nil
	}
	return nil, errors.New("unexpected query: " + sql)
}

func (d *mmxSkillDBTX) QueryRow(_ context.Context, sql string, _ ...any) pgx.Row {
	values := d.oneRow
	switch {
	case strings.Contains(sql, "MmxCountWorkspaceSkills"):
		values = []any{d.count}
	case strings.Contains(sql, "GetSkillByWorkspaceAndName"):
		values = d.oneRow
	case strings.Contains(sql, "MmxGetSkillFileByPath"):
		values = d.oneRow
	}
	if values == nil {
		return noRow{}
	}
	return mmxSingleRow{rows: &sliceRows{rows: [][]any{values}}}
}

// mmxSingleRow adapts the rows fixture to pgx.Row, which QueryRow returns.
type mmxSingleRow struct{ rows *sliceRows }

func (r mmxSingleRow) Scan(dest ...any) error {
	r.rows.Next()
	return r.rows.Scan(dest...)
}

func mmxLabelRow(skillID pgtype.UUID, name string) []any {
	return []any{
		skillID, testUUID(0xA1), testUUID(0xA2), name, "#fff",
		pgtype.Timestamptz{}, pgtype.Timestamptz{}, "skill", "",
	}
}

func TestLoadAgentSkillsWithTieredLoading_FlagOffKeepsEverySkill(t *testing.T) {
	alpha, beta := testUUID(1), testUUID(2)
	fake := &mmxSkillDBTX{
		skills: [][]any{
			skillRow(alpha, "alpha", "", "alpha body"),
			skillRow(beta, "beta", "", "beta body"),
		},
		loadModes: [][]any{{beta, "deferred"}},
	}
	svc := &TaskService{Queries: db.New(fake), FeatureFlags: mmxSkillFlag(false)}

	skills, deferred, err := svc.LoadAgentSkillsWithTieredLoading(context.Background(), testUUID(9))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(skills) != 2 || deferred != 0 {
		t.Fatalf("flag off: got %d skills / %d deferred, want 2 / 0", len(skills), deferred)
	}
}

func TestLoadAgentSkillsWithTieredLoading_DropsOnlyDeferred(t *testing.T) {
	alpha, beta, gamma := testUUID(1), testUUID(2), testUUID(3)
	fake := &mmxSkillDBTX{
		skills: [][]any{
			skillRow(alpha, "alpha", "", "alpha body"),
			skillRow(beta, "beta", "", "beta body"),
			skillRow(gamma, "gamma", "", "gamma body"),
		},
		// beta is explicitly deferred; gamma has no row and defaults to preload.
		loadModes: [][]any{{beta, "deferred"}, {alpha, "preload"}},
	}
	svc := &TaskService{Queries: db.New(fake), FeatureFlags: mmxSkillFlag(true)}

	skills, deferred, err := svc.LoadAgentSkillsWithTieredLoading(context.Background(), testUUID(9))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if deferred != 1 {
		t.Fatalf("deferred = %d, want 1", deferred)
	}
	if len(skills) != 2 || skills[0].Name != "alpha" || skills[1].Name != "gamma" {
		t.Fatalf("preload set = %v, want [alpha gamma]", []string{skills[0].Name, skills[1].Name})
	}
}

func TestMmxDeferredSkillHint(t *testing.T) {
	ctx := context.Background()
	ws := testUUID(7)
	fake := &mmxSkillDBTX{count: 12}
	svc := &TaskService{Queries: db.New(fake), FeatureFlags: mmxSkillFlag(true)}

	hint := svc.MmxDeferredSkillHint(ctx, ws, 2)
	if hint == "" {
		t.Fatal("flag on with deferred skills: hint is empty")
	}
	for _, needle := range []string{"10", "multica skill catalog search", "multica skill catalog load", "skill({ query })", "skill({ name })"} {
		if !strings.Contains(hint, needle) {
			t.Fatalf("hint %q does not contain %q", hint, needle)
		}
	}
	if len(hint) > 500 {
		t.Fatalf("hint is %d chars, want <= 500 for constant overhead", len(hint))
	}
	if got := svc.MmxDeferredSkillHint(ctx, ws, 12); got != "" {
		t.Fatalf("no deferred skills: hint = %q, want empty", got)
	}

	off := &TaskService{Queries: db.New(fake), FeatureFlags: mmxSkillFlag(false)}
	if got := off.MmxDeferredSkillHint(ctx, ws, 2); got != "" {
		t.Fatalf("flag off: hint = %q, want empty", got)
	}
}

func TestListSkillCatalog_FiltersAndProjects(t *testing.T) {
	alpha, beta := testUUID(1), testUUID(2)
	fake := &mmxSkillDBTX{
		catalog: [][]any{
			{alpha, "alpha", "first skill", int64(3)},
			{beta, "beta", "second skill", int64(9)},
		},
		labels: [][]any{mmxLabelRow(alpha, "tier:preload")},
	}
	svc := &TaskService{Queries: db.New(fake), FeatureFlags: mmxSkillFlag(true)}

	entries, err := svc.ListSkillCatalog(context.Background(), testUUID(7), "", "", 8)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(entries) != 2 || entries[0].Revision != 3 || entries[1].Revision != 9 {
		t.Fatalf("catalog entries = %+v, want both with revisions", entries)
	}
	if len(entries[0].Labels) != 1 || entries[0].Labels[0] != "tier:preload" {
		t.Fatalf("labels = %v, want [tier:preload]", entries[0].Labels)
	}

	filtered, err := svc.ListSkillCatalog(context.Background(), testUUID(7), "", "TIER:PRELOAD", 8)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(filtered) != 1 || filtered[0].Name != "alpha" {
		t.Fatalf("label filter = %+v, want only alpha", filtered)
	}

	off := &TaskService{Queries: db.New(fake), FeatureFlags: mmxSkillFlag(false)}
	empty, err := off.ListSkillCatalog(context.Background(), testUUID(7), "", "", 8)
	if err != nil || len(empty) != 0 {
		t.Fatalf("flag off: catalog = %+v, err = %v, want empty", empty, err)
	}
}

func TestLoadSkillCatalog_NotFlagAndNotFound(t *testing.T) {
	skillID := testUUID(1)
	fake := &mmxSkillDBTX{
		oneRow: skillRow(skillID, "alpha", "first", "alpha SKILL.md body"),
	}
	svc := &TaskService{Queries: db.New(fake), FeatureFlags: mmxSkillFlag(true)}

	data, err := svc.LoadSkillCatalog(context.Background(), testUUID(7), "alpha", "")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if data.Name != "alpha" || data.Content != "alpha SKILL.md body" || data.Revision != 1 {
		t.Fatalf("loaded skill = %+v, want alpha with body", data)
	}

	missing := &TaskService{Queries: db.New(&mmxSkillDBTX{}), FeatureFlags: mmxSkillFlag(true)}
	if _, err := missing.LoadSkillCatalog(context.Background(), testUUID(7), "ghost", ""); !errors.Is(err, ErrSkillCatalogNotFound) {
		t.Fatalf("missing skill: err = %v, want ErrSkillCatalogNotFound", err)
	}

	off := &TaskService{Queries: db.New(fake), FeatureFlags: mmxSkillFlag(false)}
	if _, err := off.LoadSkillCatalog(context.Background(), testUUID(7), "alpha", ""); !errors.Is(err, ErrSkillCatalogNotFound) {
		t.Fatalf("flag off: err = %v, want ErrSkillCatalogNotFound", err)
	}
}
