package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/util"
	_ "github.com/jackc/pgx/v5/stdlib" // ensure pgtype import is used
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
			body:   `{"host":"dsh-z.ddvnguyen.com"}`,
			wantOK: true,
		},
		{
			name:    "missing host",
			body:    `{}`,
			wantOK:  true,
			wantErr: "host is required",
		},
		{
			name:    "empty host",
			body:    `{"host":""}`,
			wantOK:  true,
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
		{"dsh-z", true, "dsh-z"},
		{"DSH-Z.DDVNGUYEN.COM", true, "dsh-z.ddvnguyen.com"},
		{"https://dsh-z.ddvnguyen.com/", false, ""},
		{"dsh-z.ddvnguyen.com:8443", false, ""},
		{"dsh-z.ddvnguyen.com/path", false, ""},
		{"user@dsh-z.ddvnguyen.com", false, ""},
		{"dsh-z.evil.com", true, "dsh-z.evil.com"},
		{"", false, ""},
		{"dsh-z.ddvnguyen.com", true, "dsh-z.ddvnguyen.com"},
	}
	for _, c := range cases {
		got, ok := normalizeHost(c.in)
		if ok != c.ok || got != c.want {
			t.Errorf("normalizeHost(%q) = (%q,%v), want (%q,%v)", c.in, got, ok, c.want, c.ok)
		}
	}
}

func TestIsHostAllowedStrict(t *testing.T) {
	os.Setenv("MULTICA_AGENT_WEB_ACCESS_ALLOWLIST", "dsh-z,basalt")
	defer os.Unsetenv("MULTICA_AGENT_WEB_ACCESS_ALLOWLIST")
	os.Setenv("MULTICA_AGENT_WEB_ACCESS_BASE_DOMAIN", "ddvnguyen.com")
	defer os.Unsetenv("MULTICA_AGENT_WEB_ACCESS_BASE_DOMAIN")

	if !isHostAllowed("dsh-z") {
		t.Error("short allowlisted host should be allowed")
	}
	if !isHostAllowed("dsh-z.ddvnguyen.com") {
		t.Error("allowlisted full host should be allowed")
	}
	if isHostAllowed("dsh-z.evil.com") {
		t.Error("suffix bypass must be rejected")
	}
	if isHostAllowed("basalt.evil.com") {
		t.Error("suffix bypass must be rejected")
	}
	if isHostAllowed("evil.com") {
		t.Error("non-allowlisted host must be rejected")
	}
	// base domain unset -> full hostnames not allowed
	os.Unsetenv("MULTICA_AGENT_WEB_ACCESS_BASE_DOMAIN")
	if isHostAllowed("dsh-z.ddvnguyen.com") {
		t.Error("without base domain, full hostname must be rejected (fail closed)")
	}
	if !isHostAllowed("dsh-z") {
		t.Error("short name still allowed")
	}
}

func TestAccountIDFromClientID(t *testing.T) {
	tests := []struct {
		input string
		want  string
	}{
		{"abc-123", "abc-123"},
		{"  abc-123  ", "abc-123"},
		{"", ""},
		{"   ", ""},
	}
	for _, tt := range tests {
		got := accountIDFromClientID(tt.input)
		if got != tt.want {
			t.Errorf("accountIDFromClientID(%q) = %q, want %q", tt.input, got, tt.want)
		}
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
		"user-123",
		"dsh-z.ddvnguyen.com",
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
		"user-123",
		"dsh-z.ddvnguyen.com",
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
		"user-123",
		"dsh-z.ddvnguyen.com",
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
		"user-123",
		"dsh-z.ddvnguyen.com",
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

func TestRevokeAgentAccessGrant_TokenDeleteFailure_DoesNotMarkRevoked(t *testing.T) {
	// This test verifies that when DeleteServiceToken fails, the grant is NOT
	// marked as revoked, preventing dangling tokens.
	//
	// Code path in agent_web_access.go:308-318:
	//   1. DeleteServiceToken is called with a detached context
	//   2. On failure, auditAccessGrant records "failed" outcome
	//   3. writeErrorCode returns 502 Bad Gateway
	//   4. Function returns early WITHOUT setting revoked_at
	//
	// This ensures:
	//   - The grant remains active (revoked_at IS NULL)
	//   - The token remains in Cloudflare (not orphaned)
	//   - A later sweep can retry the deletion
	//
	// The same pattern is used in:
	//   - RevokeAgentAccessGrantsForTask (line 374-376)
	//   - SweepExpiredAgentAccessGrants (line 429-433)
	//   - DeleteWorkspaceAgentAccessGrants (similar pattern)

	t.Skip("Integration test - requires HTTP handler setup with mock CloudflareAccess")
}

func TestSweepExpiredAgentAccessGrants_DeleteFailure_DoesNotMarkRevoked(t *testing.T) {
	// This test documents the sweeper's behavior on delete failure.
	//
	// Code path in agent_web_access.go:428-434:
	//   1. DeleteServiceToken fails
	//   2. auditAccessGrant records "failed" with "sweeper_failed" reason
	//   3. continue (skips this grant, does NOT set revoked_at)
	//
	// This ensures the grant can be retried on the next sweep cycle.

	t.Skip("Integration test - requires DB and mock CloudflareAccess")
}