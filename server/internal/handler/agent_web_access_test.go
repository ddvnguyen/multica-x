package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	_ "github.com/jackc/pgx/v5/stdlib" // ensure pgtype import is used
	"github.com/multica-ai/multica/server/internal/integrations/cloudflareaccess"
	"github.com/multica-ai/multica/server/internal/testutil"
	"github.com/multica-ai/multica/server/internal/util"
)

// mockDBExecutor implements dbExecutor for testing without requiring a database.
type mockDBExecutor struct {
	execFunc     func(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	queryFunc    func(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	queryRowFunc func(ctx context.Context, sql string, args ...any) pgx.Row
}

type mockPgxRows struct {
	nextFunc   func() bool
	closeFunc  func()
	scanFunc   func(dest ...any) error
	errFunc    func() error
	tagFunc    func() pgconn.CommandTag
	fieldFunc  func() []pgconn.FieldDescription
	valuesFunc func() []any
}

func (m *mockPgxRows) Next() bool {
	if m.nextFunc != nil {
		return m.nextFunc()
	}
	return false
}

func (m *mockPgxRows) Close() {
	if m.closeFunc != nil {
		m.closeFunc()
	}
}

func (m *mockPgxRows) Scan(dest ...any) error {
	if m.scanFunc != nil {
		return m.scanFunc(dest...)
	}
	return nil
}

func (m *mockPgxRows) Err() error {
	if m.errFunc != nil {
		return m.errFunc()
	}
	return nil
}

func (m *mockPgxRows) CommandTag() pgconn.CommandTag {
	if m.tagFunc != nil {
		return m.tagFunc()
	}
	return pgconn.NewCommandTag("")
}

func (m *mockPgxRows) FieldDescriptions() []pgconn.FieldDescription {
	if m.fieldFunc != nil {
		return m.fieldFunc()
	}
	return nil
}

func (m *mockPgxRows) Values() ([]any, error) {
	if m.valuesFunc != nil {
		return m.valuesFunc(), nil
	}
	return nil, nil
}

func (m *mockPgxRows) RawValues() [][]byte {
	return nil
}

func (m *mockPgxRows) Conn() *pgx.Conn {
	return nil
}

func (m *mockPgxRows) TypeMap() *pgtype.Map {
	return nil
}

func (m *mockDBExecutor) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	if m.execFunc != nil {
		return m.execFunc(ctx, sql, args...)
	}
	return pgconn.NewCommandTag("INSERT 0 1"), nil
}

func (m *mockDBExecutor) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	if m.queryFunc != nil {
		return m.queryFunc(ctx, sql, args...)
	}
	return &mockPgxRows{}, nil
}

func (m *mockDBExecutor) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	if m.queryRowFunc != nil {
		return m.queryRowFunc(ctx, sql, args...)
	}
	return nil
}

func TestAgentWebAccessGrantRequestParsing(t *testing.T) {
	tests := []struct {
		name    string
		body    string
		wantOK  bool
		wantErr string
	}{
		{
			name:   "valid request",
			body:   `{"host":"alpha.example.test"}`,
			wantOK: true,
		},
		{
			name:    "missing host",
			body:    `{}`,
			wantOK:  false,
			wantErr: "host is required",
		},
		{
			name:    "empty host",
			body:    `{"host":""}`,
			wantOK:  false,
			wantErr: "host is required",
		},
		{
			name:    "invalid json",
			body:    `not json`,
			wantOK:  false,
			wantErr: "invalid JSON body",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var req agentAccessGrantRequest
			err := json.NewDecoder(bytes.NewReader([]byte(tt.body))).Decode(&req)

			if tt.name == "invalid json" {
				if err == nil {
					t.Fatal("expected error for invalid JSON")
				}
				return
			}

			if err != nil {
				t.Fatalf("unexpected decode error: %v", err)
			}

			_, ok := normalizeHost(req.Host)
			if ok != tt.wantOK {
				t.Errorf("normalizeHost(%q) ok = %v, want %v", req.Host, ok, tt.wantOK)
			}
		})
	}
}

func TestNormalizeHostStrict(t *testing.T) {
	cases := []struct {
		in   string
		ok   bool
		want string
	}{
		{"alpha", true, "alpha"},
		{"ALPHA.EXAMPLE.TEST", true, "alpha.example.test"},
		{"https://alpha.example.test/", false, ""},
		{"alpha.example.test:8443", false, ""},
		{"alpha.example.test/path", false, ""},
		{"user@alpha.example.test", false, ""},
		{"alpha.evil.example.test", true, "alpha.evil.example.test"},
		{"", false, ""},
		{"alpha.example.test", true, "alpha.example.test"},
	}
	for _, c := range cases {
		got, ok := normalizeHost(c.in)
		if ok != c.ok || got != c.want {
			t.Errorf("normalizeHost(%q) = (%q,%v), want (%q,%v)", c.in, got, ok, c.want, c.ok)
		}
	}
}

func TestIsHostAllowedStrict(t *testing.T) {
	os.Setenv("MULTICA_AGENT_WEB_ACCESS_ALLOWLIST", "alpha,beta")
	defer os.Unsetenv("MULTICA_AGENT_WEB_ACCESS_ALLOWLIST")
	os.Setenv("MULTICA_AGENT_WEB_ACCESS_BASE_DOMAIN", "example.test")
	defer os.Unsetenv("MULTICA_AGENT_WEB_ACCESS_BASE_DOMAIN")

	if !isHostAllowed("alpha") {
		t.Error("short allowlisted host should be allowed")
	}
	if !isHostAllowed("alpha.example.test") {
		t.Error("allowlisted full host should be allowed")
	}
	if isHostAllowed("alpha.evil.example.test") {
		t.Error("suffix bypass must be rejected")
	}
	if isHostAllowed("beta.evil.example.test") {
		t.Error("suffix bypass must be rejected")
	}
	if isHostAllowed("evil.com") {
		t.Error("non-allowlisted host must be rejected")
	}
	// base domain unset -> full hostnames not allowed
	os.Unsetenv("MULTICA_AGENT_WEB_ACCESS_BASE_DOMAIN")
	if isHostAllowed("alpha.example.test") {
		t.Error("without base domain, full hostname must be rejected (fail closed)")
	}
	if !isHostAllowed("alpha") {
		t.Error("short name still allowed")
	}
}

func TestAgentAccessGrantAuditOutcomes(t *testing.T) {
	// Verify audit outcome constants are distinct and match expected values.
	outcomes := []string{
		agentAccessGrantAuditOutcomeMinted,
		agentAccessGrantAuditOutcomeRefused,
		agentAccessGrantAuditOutcomeFailed,
		agentAccessGrantAuditOutcomeRevoked,
	}

	seen := make(map[string]bool)
	for _, outcome := range outcomes {
		if seen[outcome] {
			t.Errorf("duplicate audit outcome: %s", outcome)
		}
		seen[outcome] = true
	}

	if agentAccessGrantAuditOutcomeMinted != "minted" {
		t.Errorf("minted outcome = %q, want 'minted'", agentAccessGrantAuditOutcomeMinted)
	}
	if agentAccessGrantAuditOutcomeRefused != "refused" {
		t.Errorf("refused outcome = %q, want 'refused'", agentAccessGrantAuditOutcomeRefused)
	}
	if agentAccessGrantAuditOutcomeFailed != "failed" {
		t.Errorf("failed outcome = %q, want 'failed'", agentAccessGrantAuditOutcomeFailed)
	}
	if agentAccessGrantAuditOutcomeRevoked != "revoked" {
		t.Errorf("revoked outcome = %q, want 'revoked'", agentAccessGrantAuditOutcomeRevoked)
	}
}

func TestAgentAccessGrantCap(t *testing.T) {
	if agentAccessGrantCap != 10 {
		t.Errorf("grant cap = %d, want 10", agentAccessGrantCap)
	}
}

func TestAgentAccessGrantCleanupTimeout(t *testing.T) {
	if agentAccessGrantCleanupTimeout != 30*time.Second {
		t.Errorf("cleanup timeout = %v, want 30s", agentAccessGrantCleanupTimeout)
	}
}

func TestAuditAccessGrant_RecordsFailure(t *testing.T) {
	// Test that auditAccessGrant correctly records a failed outcome.
	h := &Handler{DB: &mockDBExecutor{
		execFunc: func(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
			// Verify the SQL is an INSERT into agent_access_grant_audit
			if len(args) != 9 {
				t.Errorf("audit insert args count = %d, want 9", len(args))
			}
			// Verify outcome is "failed"
			if len(args) >= 8 {
				if outcome, ok := args[7].(string); ok && outcome != agentAccessGrantAuditOutcomeFailed {
					t.Errorf("audit outcome = %q, want 'failed'", outcome)
				}
			}
			return pgconn.NewCommandTag("INSERT 0 1"), nil
		},
	}}

	workspaceID := util.MustParseUUID("11111111-1111-1111-1111-111111111111")
	taskID := util.MustParseUUID("22222222-2222-2222-2222-222222222222")
	agentID := util.MustParseUUID("33333333-3333-3333-3333-333333333333")

	h.auditAccessGrant(
		context.Background(),
		h.DB,
		workspaceID,
		taskID,
		agentID,
		util.ParseUUIDPtr("44444444-4444-4444-4444-444444444444"),
		"alpha.example.test",
		"cf-token-456",
		"client-789",
		agentAccessGrantAuditOutcomeFailed,
		"delete_token_failed: connection refused",
	)
}

func TestAuditAccessGrant_RecordsMinted(t *testing.T) {
	// Test that auditAccessGrant correctly records a minted outcome.
	h := &Handler{DB: &mockDBExecutor{
		execFunc: func(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
			if len(args) >= 8 {
				if outcome, ok := args[7].(string); ok && outcome != agentAccessGrantAuditOutcomeMinted {
					t.Errorf("audit outcome = %q, want 'minted'", outcome)
				}
			}
			return pgconn.NewCommandTag("INSERT 0 1"), nil
		},
	}}

	workspaceID := util.MustParseUUID("11111111-1111-1111-1111-111111111111")
	taskID := util.MustParseUUID("22222222-2222-2222-2222-222222222222")
	agentID := util.MustParseUUID("33333333-3333-3333-3333-333333333333")

	h.auditAccessGrant(
		context.Background(),
		h.DB,
		workspaceID,
		taskID,
		agentID,
		util.ParseUUIDPtr("44444444-4444-4444-4444-444444444444"),
		"alpha.example.test",
		"cf-token-456",
		"client-789",
		agentAccessGrantAuditOutcomeMinted,
		"",
	)
}

func TestAuditAccessGrant_RecordsRevoked(t *testing.T) {
	// Test that auditAccessGrant correctly records a revoked outcome.
	h := &Handler{DB: &mockDBExecutor{
		execFunc: func(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
			if len(args) >= 8 {
				if outcome, ok := args[7].(string); ok && outcome != agentAccessGrantAuditOutcomeRevoked {
					t.Errorf("audit outcome = %q, want 'revoked'", outcome)
				}
			}
			return pgconn.NewCommandTag("INSERT 0 1"), nil
		},
	}}

	workspaceID := util.MustParseUUID("11111111-1111-1111-1111-111111111111")
	taskID := util.MustParseUUID("22222222-2222-2222-2222-222222222222")
	agentID := util.MustParseUUID("33333333-3333-3333-3333-333333333333")

	h.auditAccessGrant(
		context.Background(),
		h.DB,
		workspaceID,
		taskID,
		agentID,
		util.ParseUUIDPtr("44444444-4444-4444-4444-444444444444"),
		"alpha.example.test",
		"cf-token-456",
		"client-789",
		agentAccessGrantAuditOutcomeRevoked,
		"",
	)
}

func TestAuditAccessGrant_RecordsRefused(t *testing.T) {
	// Test that auditAccessGrant correctly records a refused outcome.
	h := &Handler{DB: &mockDBExecutor{
		execFunc: func(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
			if len(args) >= 8 {
				if outcome, ok := args[7].(string); ok && outcome != agentAccessGrantAuditOutcomeRefused {
					t.Errorf("audit outcome = %q, want 'refused'", outcome)
				}
			}
			return pgconn.NewCommandTag("INSERT 0 1"), nil
		},
	}}

	workspaceID := util.MustParseUUID("11111111-1111-1111-1111-111111111111")
	taskID := util.MustParseUUID("22222222-2222-2222-2222-222222222222")
	agentID := util.MustParseUUID("33333333-3333-3333-3333-333333333333")

	h.auditAccessGrant(
		context.Background(),
		h.DB,
		workspaceID,
		taskID,
		agentID,
		util.ParseUUIDPtr("44444444-4444-4444-4444-444444444444"),
		"alpha.example.test",
		"",
		"client-789",
		agentAccessGrantAuditOutcomeRefused,
		"cap_exceeded",
	)
}

func TestFormatUUID(t *testing.T) {
	uuid := pgtype.UUID{
		Bytes: [16]byte{
			0x11, 0x11, 0x11, 0x11,
			0x11, 0x11,
			0x11, 0x11,
			0x11, 0x11,
			0x11, 0x11, 0x11, 0x11, 0x11, 0x11,
		},
		Valid: true,
	}
	got := util.FormatUUID(uuid)
	want := "11111111-1111-1111-1111-111111111111"
	if got != want {
		t.Errorf("FormatUUID() = %q, want %q", got, want)
	}
}

func TestParseUUIDPtr(t *testing.T) {
	tests := []struct {
		name      string
		input     string
		wantNil   bool
		wantValid bool
	}{
		{"valid uuid", "11111111-1111-1111-1111-111111111111", false, true},
		{"empty string", "", true, false},
		{"invalid uuid", "not-a-uuid", true, false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := util.ParseUUIDPtr(tt.input)
			if tt.wantNil {
				if got != nil {
					t.Errorf("ParseUUIDPtr(%q) = %v, want nil", tt.input, got)
				}
				return
			}
			if got == nil {
				t.Errorf("ParseUUIDPtr(%q) = nil, want non-nil", tt.input)
				return
			}
			if got.Valid != tt.wantValid {
				t.Errorf("ParseUUIDPtr(%q).Valid = %v, want %v", tt.input, got.Valid, tt.wantValid)
			}
		})
	}
}

// --- Real-DB integration tests with a fake Cloudflare API ---

type fakeCloudflareAPI struct {
	mu         sync.Mutex
	createCode int
	deleteCode int
	creates    int
	deleteIDs  []string
}

func (f *fakeCloudflareAPI) handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/access/service_tokens") {
			if f.createCode != 0 && f.createCode != http.StatusOK {
				w.WriteHeader(f.createCode)
				fmt.Fprint(w, `{"success":false,"errors":[{"message":"fake create failure"}]}`)
				return
			}
			f.creates++
			id := fmt.Sprintf("tok-%d", f.creates)
			fmt.Fprintf(w, `{"success":true,"result":{"id":%q,"client_id":"client-%s","client_secret":"secret-%s","expires_at":%q}}`, id, id, id, time.Now().Add(time.Hour).Format(time.RFC3339))
			return
		}
		if r.Method == http.MethodDelete && strings.Contains(r.URL.Path, "/access/service_tokens/") {
			parts := strings.Split(r.URL.Path, "/")
			f.deleteIDs = append(f.deleteIDs, parts[len(parts)-1])
			code := f.deleteCode
			if code == 0 {
				code = http.StatusOK
			}
			w.WriteHeader(code)
			fmt.Fprint(w, `{"success":true}`)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	})
}

func (f *fakeCloudflareAPI) deleted(id string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, d := range f.deleteIDs {
		if d == id {
			return true
		}
	}
	return false
}

func webAccessTestHandler(t *testing.T, fake *fakeCloudflareAPI) (*Handler, string, string) {
	t.Helper()
	if testHandler == nil || testPool == nil {
		t.Skip("handler test database not available")
	}
	t.Setenv("MULTICA_AGENT_WEB_ACCESS_ALLOWLIST", "alpha.example.test")
	h := *testHandler
	h.DB = testPool
	h.TxStarter = testPool
	if fake != nil {
		srv := httptest.NewServer(fake.handler())
		t.Cleanup(srv.Close)
		client, err := cloudflareaccess.NewClient(cloudflareaccess.Config{APIToken: "test-token", AccountID: "acct-1", APIBase: srv.URL, HTTPClient: srv.Client()})
		if err != nil {
			t.Fatalf("cloudflare client: %v", err)
		}
		h.CloudflareAccess = client
	} else {
		h.CloudflareAccess = nil
	}
	agentID := dbfx.Agent(t, "web access agent", handlerTestRuntimeID(t), nil)
	taskID := dbfx.Task(t, agentID, testutil.Cols{"status": "running", "runtime_id": handlerTestRuntimeID(t), "dispatched_at": testutil.Raw("now()"), "started_at": testutil.Raw("now()")})
	dbfx.Cleanup(t, `DELETE FROM agent_access_grant_audit WHERE task_id=$1`, taskID)
	dbfx.Cleanup(t, `DELETE FROM agent_access_grant WHERE task_id=$1`, taskID)
	return &h, taskID, agentID
}

func webAccessRequest(t *testing.T, taskID, path, body string) *http.Request {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	req.Header.Set("X-Actor-Source", "task_token")
	req.Header.Set("X-Task-ID", taskID)
	req.Header.Set("X-Workspace-ID", testWorkspaceID)
	req.Header.Set("X-User-ID", testUserID)
	req.Header.Set("Content-Type", "application/json")
	return req
}

func insertWebAccessGrant(t *testing.T, taskID, agentID, cfID, clientID string, expires time.Time) string {
	t.Helper()
	var id string
	err := testPool.QueryRow(context.Background(), `INSERT INTO agent_access_grant (workspace_id, task_id, agent_id, user_id, host, cf_service_token_id, client_id, expires_at) VALUES ($1,$2,$3,$4,'alpha.example.test',$5,$6,$7) RETURNING id::text`, testWorkspaceID, taskID, agentID, testUserID, cfID, clientID, expires).Scan(&id)
	if err != nil {
		t.Fatalf("insert grant: %v", err)
	}
	return id
}

func webAccessGrantRevoked(t *testing.T, grantID string) bool {
	t.Helper()
	var revoked bool
	err := testPool.QueryRow(context.Background(), `SELECT revoked_at IS NOT NULL FROM agent_access_grant WHERE id=$1`, grantID).Scan(&revoked)
	if err != nil {
		t.Fatalf("grant revoked lookup: %v", err)
	}
	return revoked
}

func webAccessAuditCount(t *testing.T, taskID, outcome string) int {
	t.Helper()
	var n int
	err := testPool.QueryRow(context.Background(), `SELECT count(*) FROM agent_access_grant_audit WHERE task_id=$1 AND outcome=$2`, taskID, outcome).Scan(&n)
	if err != nil {
		t.Fatalf("audit count: %v", err)
	}
	return n
}

func TestIssueAgentAccessGrant_RefusedHostIsAudited(t *testing.T) {
	fake := &fakeCloudflareAPI{}
	h, taskID, _ := webAccessTestHandler(t, fake)
	rec := httptest.NewRecorder()
	h.IssueAgentAccessGrant(rec, webAccessRequest(t, taskID, "/api/agent/access/grant", `{"host":"evil.example.test"}`))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want 403; body=%s", rec.Code, rec.Body.String())
	}
	if n := webAccessAuditCount(t, taskID, "refused"); n != 1 {
		t.Fatalf("refused audit rows = %d, want 1", n)
	}
}

func TestIssueAgentAccessGrant_MintsAndAudits(t *testing.T) {
	fake := &fakeCloudflareAPI{}
	h, taskID, _ := webAccessTestHandler(t, fake)
	rec := httptest.NewRecorder()
	h.IssueAgentAccessGrant(rec, webAccessRequest(t, taskID, "/api/agent/access/grant", `{"host":"alpha.example.test"}`))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}
	var resp agentAccessGrant
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if resp.ClientID != "client-tok-1" || resp.ClientSecret != "secret-tok-1" || resp.GrantID == "" {
		t.Fatalf("unexpected response: %+v", resp)
	}
	var cfID, clientID string
	if err := testPool.QueryRow(context.Background(), `SELECT cf_service_token_id, client_id FROM agent_access_grant WHERE id=$1`, resp.GrantID).Scan(&cfID, &clientID); err != nil {
		t.Fatalf("grant lookup: %v", err)
	}
	if cfID != "tok-1" || clientID != "client-tok-1" {
		t.Fatalf("grant row = (%q,%q), want (tok-1, client-tok-1)", cfID, clientID)
	}
	if n := webAccessAuditCount(t, taskID, "minted"); n != 1 {
		t.Fatalf("minted audit rows = %d, want 1", n)
	}
}

func TestIssueAgentAccessGrant_CapUnderConcurrency(t *testing.T) {
	fake := &fakeCloudflareAPI{}
	h, taskID, agentID := webAccessTestHandler(t, fake)
	for i := 0; i < agentAccessGrantCap-1; i++ {
		insertWebAccessGrant(t, taskID, agentID, fmt.Sprintf("seed-%d", i), fmt.Sprintf("seed-client-%d", i), time.Now().Add(time.Hour))
	}
	codes := make([]int, 2)
	var wg sync.WaitGroup
	for i := range codes {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			rec := httptest.NewRecorder()
			h.IssueAgentAccessGrant(rec, webAccessRequest(t, taskID, "/api/agent/access/grant", `{"host":"alpha.example.test"}`))
			codes[i] = rec.Code
		}(i)
	}
	wg.Wait()
	okCount, refusedCount := 0, 0
	for _, c := range codes {
		if c == http.StatusOK {
			okCount++
		}
		if c == http.StatusForbidden {
			refusedCount++
		}
	}
	if okCount != 1 || refusedCount != 1 {
		t.Fatalf("codes = %v, want one 200 and one 403", codes)
	}
	var active int
	if err := testPool.QueryRow(context.Background(), `SELECT count(*) FROM agent_access_grant WHERE task_id=$1 AND revoked_at IS NULL`, taskID).Scan(&active); err != nil {
		t.Fatalf("active count: %v", err)
	}
	if active != agentAccessGrantCap {
		t.Fatalf("active grants = %d, want cap %d", active, agentAccessGrantCap)
	}
}

func TestIssueAgentAccessGrant_CloudflareFailureReleasesReservation(t *testing.T) {
	fake := &fakeCloudflareAPI{createCode: http.StatusInternalServerError}
	h, taskID, _ := webAccessTestHandler(t, fake)
	rec := httptest.NewRecorder()
	h.IssueAgentAccessGrant(rec, webAccessRequest(t, taskID, "/api/agent/access/grant", `{"host":"alpha.example.test"}`))
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("status = %d, want 502; body=%s", rec.Code, rec.Body.String())
	}
	var active int
	if err := testPool.QueryRow(context.Background(), `SELECT count(*) FROM agent_access_grant WHERE task_id=$1 AND revoked_at IS NULL`, taskID).Scan(&active); err != nil {
		t.Fatalf("active count: %v", err)
	}
	if active != 0 {
		t.Fatalf("active grants = %d, want 0 (reservation released)", active)
	}
	if n := webAccessAuditCount(t, taskID, "failed"); n < 1 {
		t.Fatalf("failed audit rows = %d, want >=1", n)
	}
}

func TestIssueAgentAccessGrant_AuditFailureFailsClosed(t *testing.T) {
	fake := &fakeCloudflareAPI{}
	h, taskID, _ := webAccessTestHandler(t, fake)
	// Scoped fault injection: mint audits for THIS task fail inside the fill tx.
	if _, err := testPool.Exec(context.Background(), `CREATE OR REPLACE FUNCTION pg_temp.m982_fail_mint_audit() RETURNS trigger AS $fn$ BEGIN IF NEW.task_id=$1 AND NEW.outcome='minted' THEN RAISE EXCEPTION 'injected audit failure'; END IF; RETURN NEW; END $fn$ LANGUAGE plpgsql`); err != nil {
		// pg_temp functions do not persist across pooled connections; use a real scoped trigger instead.
		t.Logf("temp function unavailable (%v); using trigger on table", err)
	}
	// Real (session-independent) scoped trigger function.
	funcName := "m982_fail_mint_audit_" + strings.ReplaceAll(taskID, "-", "_")
	if _, err := testPool.Exec(context.Background(), fmt.Sprintf(`CREATE OR REPLACE FUNCTION %s() RETURNS trigger AS $fn$ BEGIN IF NEW.outcome='minted' THEN RAISE EXCEPTION 'injected audit failure'; END IF; RETURN NEW; END $fn$ LANGUAGE plpgsql`, funcName)); err != nil {
		t.Fatalf("create trigger function: %v", err)
	}
	triggerName := "m982_fail_mint_audit_trg_" + strings.ReplaceAll(taskID, "-", "_")
	if _, err := testPool.Exec(context.Background(), fmt.Sprintf(`CREATE TRIGGER %s BEFORE INSERT ON agent_access_grant_audit FOR EACH ROW WHEN (NEW.task_id = '%s'::uuid) EXECUTE FUNCTION %s()`, triggerName, taskID, funcName)); err != nil {
		t.Fatalf("create trigger: %v", err)
	}
	t.Cleanup(func() {
		_, _ = testPool.Exec(context.Background(), fmt.Sprintf(`DROP TRIGGER IF EXISTS %s ON agent_access_grant_audit`, triggerName))
		_, _ = testPool.Exec(context.Background(), fmt.Sprintf(`DROP FUNCTION IF EXISTS %s()`, funcName))
	})
	rec := httptest.NewRecorder()
	h.IssueAgentAccessGrant(rec, webAccessRequest(t, taskID, "/api/agent/access/grant", `{"host":"alpha.example.test"}`))
	if rec.Code != http.StatusOK && rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500 (fail closed, no credential)", rec.Code)
	}
	if rec.Code == http.StatusOK {
		t.Fatalf("minted audit failed but handler returned 200 with credentials: %s", rec.Body.String())
	}
	if !fake.deleted("tok-1") {
		t.Fatalf("upstream token tok-1 was not deleted after audit failure; deletes=%v", fake.deleteIDs)
	}
	var active int
	if err := testPool.QueryRow(context.Background(), `SELECT count(*) FROM agent_access_grant WHERE task_id=$1 AND revoked_at IS NULL`, taskID).Scan(&active); err != nil {
		t.Fatalf("active count: %v", err)
	}
	if active != 0 {
		t.Fatalf("active grants = %d, want 0", active)
	}
}

func TestRevokeAgentAccessGrant_DeleteFailureKeepsGrantActive(t *testing.T) {
	fake := &fakeCloudflareAPI{deleteCode: http.StatusBadGateway}
	h, taskID, agentID := webAccessTestHandler(t, fake)
	grantID := insertWebAccessGrant(t, taskID, agentID, "tok-del-fail", "client-del-fail", time.Now().Add(time.Hour))
	rec := httptest.NewRecorder()
	h.RevokeAgentAccessGrant(rec, webAccessRequest(t, taskID, "/api/agent/access/revoke", `{"client_id":"client-del-fail"}`))
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("status = %d, want 502; body=%s", rec.Code, rec.Body.String())
	}
	if webAccessGrantRevoked(t, grantID) {
		t.Fatalf("grant marked revoked despite failed upstream delete")
	}
	if n := webAccessAuditCount(t, taskID, "failed"); n < 1 {
		t.Fatalf("failed audit rows = %d, want >=1", n)
	}
}

func TestRevokeAgentAccessGrant_UnconfiguredClientKeepsGrantActive(t *testing.T) {
	h, taskID, agentID := webAccessTestHandler(t, nil)
	grantID := insertWebAccessGrant(t, taskID, agentID, "tok-noconfig", "client-noconfig", time.Now().Add(time.Hour))
	rec := httptest.NewRecorder()
	h.RevokeAgentAccessGrant(rec, webAccessRequest(t, taskID, "/api/agent/access/revoke", `{"client_id":"client-noconfig"}`))
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("status = %d, want 502; body=%s", rec.Code, rec.Body.String())
	}
	if webAccessGrantRevoked(t, grantID) {
		t.Fatalf("grant marked revoked without upstream delete (client unconfigured)")
	}
	if n := webAccessAuditCount(t, taskID, "failed"); n < 1 {
		t.Fatalf("failed audit rows = %d, want >=1", n)
	}
}

func TestRevokeAgentAccessGrantsForTask_EndOfTask(t *testing.T) {
	fake := &fakeCloudflareAPI{}
	h, taskID, agentID := webAccessTestHandler(t, fake)
	grantID := insertWebAccessGrant(t, taskID, agentID, "tok-taskend", "client-taskend", time.Now().Add(time.Hour))
	h.RevokeAgentAccessGrantsForTask(context.Background(), util.MustParseUUID(taskID))
	if !webAccessGrantRevoked(t, grantID) {
		t.Fatalf("grant not revoked at task end")
	}
	if !fake.deleted("tok-taskend") {
		t.Fatalf("upstream token not deleted at task end")
	}
	if n := webAccessAuditCount(t, taskID, "revoked"); n < 1 {
		t.Fatalf("revoked audit rows = %d, want >=1", n)
	}
}

func TestSweepExpiredAgentAccessGrants_ExpiredAndEndedTask(t *testing.T) {
	fake := &fakeCloudflareAPI{}
	h, taskID, agentID := webAccessTestHandler(t, fake)
	expiredID := insertWebAccessGrant(t, taskID, agentID, "tok-expired", "client-expired", time.Now().Add(-time.Hour))
	if n := h.SweepExpiredAgentAccessGrants(context.Background()); n < 1 {
		t.Fatalf("swept = %d, want >=1", n)
	}
	if !webAccessGrantRevoked(t, expiredID) {
		t.Fatalf("expired grant not revoked by sweeper")
	}
	if !fake.deleted("tok-expired") {
		t.Fatalf("expired upstream token not deleted by sweeper")
	}
	// Ended task, unexpired grant: second fixture task completed.
	task2 := dbfx.Task(t, agentID, testutil.Cols{"status": "completed", "runtime_id": handlerTestRuntimeID(t)})
	dbfx.Cleanup(t, `DELETE FROM agent_access_grant_audit WHERE task_id=$1`, task2)
	dbfx.Cleanup(t, `DELETE FROM agent_access_grant WHERE task_id=$1`, task2)
	endedID := insertWebAccessGrant(t, task2, agentID, "tok-ended", "client-ended", time.Now().Add(time.Hour))
	if n := h.SweepExpiredAgentAccessGrants(context.Background()); n < 1 {
		t.Fatalf("swept ended-task grant = %d, want >=1", n)
	}
	if !webAccessGrantRevoked(t, endedID) {
		t.Fatalf("ended-task grant not revoked by sweeper")
	}
	if !fake.deleted("tok-ended") {
		t.Fatalf("ended-task upstream token not deleted by sweeper")
	}
}

func TestSweepExpiredAgentAccessGrants_DeleteFailureAuditedWithIDs(t *testing.T) {
	fake := &fakeCloudflareAPI{deleteCode: http.StatusInternalServerError}
	h, taskID, agentID := webAccessTestHandler(t, fake)
	grantID := insertWebAccessGrant(t, taskID, agentID, "tok-sweep-fail", "client-sweep-fail", time.Now().Add(-time.Hour))
	h.SweepExpiredAgentAccessGrants(context.Background())
	if webAccessGrantRevoked(t, grantID) {
		t.Fatalf("grant marked revoked despite sweeper delete failure")
	}
	var n int
	if err := testPool.QueryRow(context.Background(), `SELECT count(*) FROM agent_access_grant_audit WHERE task_id=$1 AND agent_id=$2 AND outcome='failed'`, taskID, agentID).Scan(&n); err != nil {
		t.Fatalf("sweeper failed audit count: %v", err)
	}
	if n < 1 {
		t.Fatalf("sweeper failed audit rows with grant ids = %d, want >=1 (ids must come from the grant row)", n)
	}
}

func TestDeleteWorkspaceAgentAccessGrants_DeletesUpstreamAndAudits(t *testing.T) {
	fake := &fakeCloudflareAPI{}
	h, taskID, agentID := webAccessTestHandler(t, fake)
	grantID := insertWebAccessGrant(t, taskID, agentID, "tok-wsdel", "client-wsdel", time.Now().Add(time.Hour))
	h.DeleteWorkspaceAgentAccessGrants(context.Background(), util.MustParseUUID(testWorkspaceID))
	if !fake.deleted("tok-wsdel") {
		t.Fatalf("workspace-delete did not delete upstream token")
	}
	if !webAccessGrantRevoked(t, grantID) {
		t.Fatalf("grant not marked revoked by workspace delete")
	}
	var n int
	if err := testPool.QueryRow(context.Background(), `SELECT count(*) FROM agent_access_grant_audit WHERE task_id=$1 AND agent_id=$2 AND outcome='revoked'`, taskID, agentID).Scan(&n); err != nil {
		t.Fatalf("workspace-delete audit count: %v", err)
	}
	if n < 1 {
		t.Fatalf("workspace-delete revoked audit rows with grant ids = %d, want >=1", n)
	}
}

func TestDeleteWorkspaceAgentAccessGrants_UnconfiguredClientLeavesActive(t *testing.T) {
	h, taskID, agentID := webAccessTestHandler(t, nil)
	grantID := insertWebAccessGrant(t, taskID, agentID, "tok-ws-noconfig", "client-ws-noconfig", time.Now().Add(time.Hour))
	h.DeleteWorkspaceAgentAccessGrants(context.Background(), util.MustParseUUID(testWorkspaceID))
	if webAccessGrantRevoked(t, grantID) {
		t.Fatalf("grant marked revoked without upstream delete (client unconfigured)")
	}
}
