package handler

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/multica-ai/multica/server/internal/featureflags"
	"github.com/multica-ai/multica/server/internal/service"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/featureflag"
)

func mmxCatalogUUID(b byte) pgtype.UUID {
	return pgtype.UUID{Bytes: [16]byte{b}, Valid: true}
}

func mmxCatalogFlag(enabled bool) *featureflag.Service {
	provider := featureflag.NewStaticProvider()
	provider.Set(featureflags.MmxSkillTieredLoading, featureflag.Rule{Default: enabled})
	return featureflag.NewService(provider)
}

type mmxCatalogDBTX struct {
	rows   [][]any
	oneRow []any
}

func (d *mmxCatalogDBTX) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	return pgconn.NewCommandTag(""), nil
}

func (d *mmxCatalogDBTX) Query(_ context.Context, sql string, _ ...any) (pgx.Rows, error) {
	if strings.Contains(sql, "ListLabelsForSkills") {
		return &mmxCatalogRows{}, nil
	}
	return &mmxCatalogRows{rows: d.rows}, nil
}

func (d *mmxCatalogDBTX) QueryRow(context.Context, string, ...any) pgx.Row {
	if d.oneRow == nil {
		return mmxCatalogNoRow{}
	}
	return mmxCatalogSingleRow{&mmxCatalogRows{rows: [][]any{d.oneRow}}}
}

type mmxCatalogSingleRow struct{ rows *mmxCatalogRows }

func (r mmxCatalogSingleRow) Scan(dest ...any) error {
	r.rows.Next()
	return r.rows.Scan(dest...)
}

type mmxCatalogNoRow struct{}

func (mmxCatalogNoRow) Scan(...any) error { return pgx.ErrNoRows }

// mmxCatalogRows is a pgx.Rows/pgx.Row double that scans values positionally.
type mmxCatalogRows struct {
	rows [][]any
	i    int
}

func (r *mmxCatalogRows) Close()                                       {}
func (r *mmxCatalogRows) Err() error                                   { return nil }
func (r *mmxCatalogRows) CommandTag() pgconn.CommandTag                { return pgconn.NewCommandTag("") }
func (r *mmxCatalogRows) FieldDescriptions() []pgconn.FieldDescription { return nil }
func (r *mmxCatalogRows) Values() ([]any, error)                       { return nil, nil }
func (r *mmxCatalogRows) RawValues() [][]byte                          { return nil }
func (r *mmxCatalogRows) Conn() *pgx.Conn                              { return nil }
func (r *mmxCatalogRows) TypeMap() *pgtype.Map                         { return nil }

func (r *mmxCatalogRows) Next() bool {
	if r.i >= len(r.rows) {
		return false
	}
	r.i++
	return true
}

func (r *mmxCatalogRows) Scan(dest ...any) error {
	if r.i == 0 || r.i > len(r.rows) {
		return errors.New("Scan outside a row")
	}
	values := r.rows[r.i-1]
	if len(values) != len(dest) {
		return errors.New("column count mismatch")
	}
	// All catalog columns are simple scalars; reflect-free assignment covers
	// the generated row structs used here (pgtype.UUID, string, int64).
	for i := range dest {
		switch out := dest[i].(type) {
		case *pgtype.UUID:
			if v, ok := values[i].(pgtype.UUID); ok {
				*out = v
			}
		case *string:
			if v, ok := values[i].(string); ok {
				*out = v
			}
		case *int64:
			if v, ok := values[i].(int64); ok {
				*out = v
			}
		case *int32:
			if v, ok := values[i].(int32); ok {
				*out = v
			}
		case *[]pgtype.UUID:
			if v, ok := values[i].([]pgtype.UUID); ok {
				*out = v
			}
		}
	}
	return nil
}

func mmxCatalogHandler(enabled bool, fake *mmxCatalogDBTX) (*Handler, chi.Router) {
	flags := mmxCatalogFlag(enabled)
	svc := &service.TaskService{Queries: db.New(fake), FeatureFlags: flags}
	h := &Handler{TaskService: svc, FeatureFlags: flags}
	r := chi.NewRouter()
	r.With(h.RequireMmxSkillCatalog).Get("/api/workspaces/{id}/mmx/skills/catalog", h.ListSkillCatalog)
	r.With(h.RequireMmxSkillCatalog).Get("/api/workspaces/{id}/mmx/skills/catalog/{name}", h.GetSkillCatalogItem)
	return h, r
}

func TestSkillCatalogGateOffReturns404(t *testing.T) {
	_, router := mmxCatalogHandler(false, &mmxCatalogDBTX{})
	req := httptest.NewRequest(http.MethodGet, "/api/workspaces/"+mmxCatalogUUID(1).String()+"/mmx/skills/catalog", nil)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("flag off: status = %d, want 404", rec.Code)
	}
}

func TestSkillCatalogListAndLoad(t *testing.T) {
	skillID := mmxCatalogUUID(2)
	fake := &mmxCatalogDBTX{
		rows:   [][]any{{skillID, "alpha", "first skill", int64(4)}},
		oneRow: []any{skillID, mmxCatalogUUID(9), "alpha", "first", "alpha body", []byte(nil), pgtype.UUID{}, pgtype.Timestamptz{}, pgtype.Timestamptz{}, pgtype.UUID{}, int64(4), "workspace", []pgtype.UUID(nil)},
	}
	_, router := mmxCatalogHandler(true, fake)
	base := "/api/workspaces/" + mmxCatalogUUID(1).String() + "/mmx/skills/catalog"

	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, base+"?limit=8", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("list: status = %d body = %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"revision":4`) || !strings.Contains(rec.Body.String(), `"name":"alpha"`) {
		t.Fatalf("list body = %s, want compact entries with revision", rec.Body.String())
	}

	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, base+"/alpha", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("load: status = %d body = %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "alpha body") {
		t.Fatalf("load body = %s, want SKILL.md content", rec.Body.String())
	}
}

func TestSkillCatalogBadLimit(t *testing.T) {
	_, router := mmxCatalogHandler(true, &mmxCatalogDBTX{})
	base := "/api/workspaces/" + mmxCatalogUUID(1).String() + "/mmx/skills/catalog"
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, base+"?limit=999", nil))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("limit=999: status = %d, want 400", rec.Code)
	}
}
