package service

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/multica-ai/multica/server/internal/dispatch"
	obsmetrics "github.com/multica-ai/multica/server/internal/metrics"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

func TestAgentReadinessBatch_MixedVerdictsAndMetrics(t *testing.T) {
	t.Parallel()

	rtOnline := mustUUID(t, "11111111-1111-1111-1111-111111111111")
	rtOffline := mustUUID(t, "22222222-2222-2222-2222-222222222222")
	rtBlocked := mustUUID(t, "33333333-3333-3333-3333-333333333333")
	rtMissing := mustUUID(t, "44444444-4444-4444-4444-444444444444")

	agentOnline := db.Agent{ID: mustUUID(t, "aaaaaaaa-0000-0000-0000-000000000001"), RuntimeID: rtOnline}
	agentOffline := db.Agent{ID: mustUUID(t, "aaaaaaaa-0000-0000-0000-000000000002"), RuntimeID: rtOffline}
	agentBlocked := db.Agent{ID: mustUUID(t, "aaaaaaaa-0000-0000-0000-000000000003"), RuntimeID: rtBlocked}
	agentMissing := db.Agent{ID: mustUUID(t, "aaaaaaaa-0000-0000-0000-000000000004"), RuntimeID: rtMissing}
	agentUnbound := db.Agent{ID: mustUUID(t, "aaaaaaaa-0000-0000-0000-000000000005")}
	agentArchived := db.Agent{ID: mustUUID(t, "aaaaaaaa-0000-0000-0000-000000000006"), ArchivedAt: pgtype.Timestamptz{Valid: true}, RuntimeID: rtOnline}

	m := obsmetrics.NewBusinessMetrics()
	lookup := RuntimeLookup{
		Queries: db.New(readinessRuntimeRowsDBTX{rows: []db.AgentRuntime{
			{ID: rtOnline, Status: "online"},
			{ID: rtOffline, Status: "offline"},
			{ID: rtBlocked, Status: "offline", Metadata: []byte(`{"offline_reason":{"code":"not_executable","detail":"bad binary"}}`)},
		}}),
		Metrics: m,
		Source:  obsmetrics.RuntimeLookupSourceComment,
	}

	verdicts, err := AgentReadinessBatch(context.Background(), lookup, []db.Agent{
		agentOnline, agentOffline, agentBlocked, agentMissing, agentUnbound, agentArchived,
	})
	if err != nil {
		t.Fatalf("AgentReadinessBatch error = %v, want nil", err)
	}

	if v := verdicts[util.UUIDToString(agentOnline.ID)]; !v.Ready() {
		t.Errorf("online agent verdict = %+v, want Ready", v)
	}
	if v := verdicts[util.UUIDToString(agentOffline.ID)]; v.Availability != AgentWaitable || v.Blocked() {
		t.Errorf("offline agent verdict = %+v, want Waitable (not blocked)", v)
	}
	if v := verdicts[util.UUIDToString(agentBlocked.ID)]; !v.Blocked() || v.Reason != dispatch.ReasonRuntimeUnusable {
		t.Errorf("blocked agent verdict = %+v, want Blocked/runtime_unusable", v)
	}
	if _, ok := verdicts[util.UUIDToString(agentMissing.ID)]; ok {
		t.Errorf("missing runtime agent should be omitted from verdicts map")
	}
	if v := verdicts[util.UUIDToString(agentUnbound.ID)]; !v.Blocked() || v.Reason != dispatch.ReasonAgentRuntimeRequired {
		t.Errorf("unbound agent verdict = %+v, want Blocked/agent_runtime_required", v)
	}
	if v := verdicts[util.UUIDToString(agentArchived.ID)]; !v.Blocked() || v.Reason != dispatch.ReasonTargetUnavailable {
		t.Errorf("archived agent verdict = %+v, want Blocked/target_unavailable", v)
	}

	// Only the 4 non-archived runtime-bound agents should have been queried via GetMany.
	if n := lookupCount(t, m, obsmetrics.RuntimeLookupSourceComment, obsmetrics.RuntimeLookupResultOK); n != 3 {
		t.Errorf("comment/ok = %v, want 3", n)
	}
	if n := lookupCount(t, m, obsmetrics.RuntimeLookupSourceComment, obsmetrics.RuntimeLookupResultNotFound); n != 1 {
		t.Errorf("comment/not_found = %v, want 1", n)
	}
}

func TestAgentReadinessBatch_GetManyErrorPreservesUnboundVerdicts(t *testing.T) {
	t.Parallel()

	dbErr := errors.New("connection reset")
	m := obsmetrics.NewBusinessMetrics()
	lookup := RuntimeLookup{
		Queries: db.New(scanErrDBTX{err: dbErr}),
		Metrics: m,
		Source:  obsmetrics.RuntimeLookupSourceComment,
	}

	agentBound := db.Agent{ID: mustUUID(t, "bbbbbbbb-0000-0000-0000-000000000001"), RuntimeID: mustUUID(t, "11111111-1111-1111-1111-111111111111")}
	agentUnbound := db.Agent{ID: mustUUID(t, "bbbbbbbb-0000-0000-0000-000000000002")}

	verdicts, err := AgentReadinessBatch(context.Background(), lookup, []db.Agent{agentBound, agentUnbound})
	if !errors.Is(err, dbErr) {
		t.Fatalf("AgentReadinessBatch error = %v, want %v", err, dbErr)
	}
	if _, ok := verdicts[util.UUIDToString(agentBound.ID)]; ok {
		t.Errorf("bound agent must be omitted on GetMany error")
	}
	if v := verdicts[util.UUIDToString(agentUnbound.ID)]; !v.Blocked() || v.Reason != dispatch.ReasonAgentRuntimeRequired {
		t.Errorf("unbound agent verdict = %+v, want Blocked/agent_runtime_required", v)
	}
	if n := lookupCount(t, m, obsmetrics.RuntimeLookupSourceComment, obsmetrics.RuntimeLookupResultError); n != 1 {
		t.Errorf("comment/error = %v, want 1", n)
	}
}

type readinessRuntimeRowsDBTX struct {
	rows []db.AgentRuntime
}

func (d readinessRuntimeRowsDBTX) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	return pgconn.CommandTag{}, nil
}

func (d readinessRuntimeRowsDBTX) Query(context.Context, string, ...any) (pgx.Rows, error) {
	return &readinessRuntimeRows{rows: d.rows}, nil
}

func (d readinessRuntimeRowsDBTX) QueryRow(context.Context, string, ...any) pgx.Row {
	return errRow{err: pgx.ErrNoRows}
}

type readinessRuntimeRows struct {
	rows []db.AgentRuntime
	i    int
}

func (r *readinessRuntimeRows) Close()                                       {}
func (r *readinessRuntimeRows) Err() error                                   { return nil }
func (r *readinessRuntimeRows) CommandTag() pgconn.CommandTag                { return pgconn.CommandTag{} }
func (r *readinessRuntimeRows) FieldDescriptions() []pgconn.FieldDescription { return nil }
func (r *readinessRuntimeRows) Values() ([]any, error)                       { return nil, nil }
func (r *readinessRuntimeRows) RawValues() [][]byte                          { return nil }
func (r *readinessRuntimeRows) Conn() *pgx.Conn                              { return nil }
func (r *readinessRuntimeRows) TypeMap() *pgtype.Map                         { return nil }

func (r *readinessRuntimeRows) Next() bool {
	if r.i >= len(r.rows) {
		return false
	}
	r.i++
	return true
}

func (r *readinessRuntimeRows) Scan(dest ...any) error {
	row := r.rows[r.i-1]
	if len(dest) > 0 {
		if p, ok := dest[0].(*pgtype.UUID); ok {
			*p = row.ID
		}
	}
	if len(dest) > 6 {
		if p, ok := dest[6].(*string); ok {
			*p = row.Status
		}
	}
	if len(dest) > 8 {
		if p, ok := dest[8].(*[]byte); ok {
			*p = row.Metadata
		}
	}
	if len(dest) > 12 {
		if p, ok := dest[12].(*pgtype.UUID); ok {
			*p = row.OwnerID
		}
	}
	if len(dest) > 14 {
		if p, ok := dest[14].(*string); ok {
			*p = row.Visibility
		}
	}
	return nil
}
