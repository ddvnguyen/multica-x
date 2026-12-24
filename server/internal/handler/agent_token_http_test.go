package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/auth"
	"github.com/multica-ai/multica/server/internal/middleware"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// Agent token tests (M-983). These drive the handlers and the auth middleware
// directly against the test database and pin the documented contract: human
// members mint/list/revoke, the plaintext is returned once, revoked/expired
// tokens stop authenticating, machine credentials cannot mint, and a
// conflicting workspace selector is refused.

func mustUUID(t *testing.T, s string) pgtype.UUID {
	t.Helper()
	u, err := util.ParseUUID(s)
	if err != nil {
		t.Fatalf("parse uuid %q: %v", s, err)
	}
	return u
}

// mintTestAgentToken inserts a live mag_ row directly so a test owns the
// token it authenticates with.
func mintTestAgentToken(t *testing.T, agentID string) string {
	t.Helper()
	raw, err := auth.GenerateAgentToken()
	if err != nil {
		t.Fatalf("generate agent token: %v", err)
	}
	if _, err := testHandler.Queries.CreateAgentToken(t.Context(), db.CreateAgentTokenParams{
		WorkspaceID: mustUUID(t, testWorkspaceID),
		AgentID:     mustUUID(t, agentID),
		UserID:      mustUUID(t, testUserID),
		Name:        "test",
		TokenHash:   auth.HashToken(raw),
		TokenPrefix: raw[:12],
		ExpiresAt: pgtype.Timestamptz{
			Time:  time.Now().Add(24 * time.Hour),
			Valid: true,
		},
	}); err != nil {
		t.Fatalf("create agent token: %v", err)
	}
	t.Cleanup(func() {
		_, _ = testPool.Exec(context.Background(), `DELETE FROM agent_token WHERE token_hash = $1`, auth.HashToken(raw))
	})
	return raw
}

func tokenRequest(method, agentID string, body any) *http.Request {
	req := newRequest(method, "/api/agents/"+agentID+"/tokens", body)
	return withURLParam(req, "id", agentID)
}

// tokenRowID resolves the row id of a minted token from its plaintext.
func tokenRowID(t *testing.T, raw string) string {
	t.Helper()
	var id string
	if err := testPool.QueryRow(t.Context(), `SELECT id::text FROM agent_token WHERE token_hash=$1`, auth.HashToken(raw)).Scan(&id); err != nil {
		t.Fatalf("resolve token id: %v", err)
	}
	return id
}

// tokenStatus runs the real auth middleware against a mag_ request and
// returns the status code (200 when the token is accepted).
func tokenStatus(t *testing.T, raw, query string) int {
	t.Helper()
	req := httptest.NewRequest("GET", "/api/agents/x/tokens"+query, nil)
	req.Header.Set("Authorization", "Bearer "+raw)
	w := httptest.NewRecorder()
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusOK) })
	middleware.Auth(testHandler.Queries, nil, nil, nil)(next).ServeHTTP(w, req)
	return w.Code
}

func TestAgentTokenRoutesOverHTTP(t *testing.T) {
	if testHandler == nil || testPool == nil {
		t.Skip("database not available")
	}
	agent := createHandlerTestAgent(t, "M983 http token agent", []byte(`{}`))
	t.Cleanup(func() {
		_, _ = testPool.Exec(context.Background(), `DELETE FROM agent_token WHERE agent_id=$1`, agent)
	})

	// mint: returns the plaintext exactly once.
	req := tokenRequest("POST", agent, map[string]any{"name": "ci"})
	w := httptest.NewRecorder()
	testHandler.CreateAgentToken(w, req)
	if w.Code != http.StatusCreated {
		t.Fatalf("mint = %d: %s", w.Code, w.Body.String())
	}
	var minted struct {
		Token string `json:"token"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &minted); err != nil {
		t.Fatalf("decode mint: %v", err)
	}
	if minted.Token == "" || !strings.HasPrefix(minted.Token, "mag_") {
		t.Fatalf("mint token not a mag_ token: %q", minted.Token)
	}
	raw := minted.Token

	// list: the token is not echoed, only its prefix appears.
	req = tokenRequest("GET", agent, nil)
	w = httptest.NewRecorder()
	testHandler.ListAgentTokens(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("list = %d: %s", w.Code, w.Body.String())
	}
	if strings.Contains(w.Body.String(), raw) {
		t.Fatalf("list leaked the plaintext token: %s", w.Body.String())
	}
	if !strings.Contains(w.Body.String(), `"token_prefix":"`+raw[:12]+`"`) {
		t.Fatalf("list missing prefix %s: %s", raw[:12], w.Body.String())
	}

	// revoke: 204, and the token no longer authenticates.
	tokenID := tokenRowID(t, raw)
	req = withURLParams(tokenRequest("DELETE", agent, nil), "id", agent, "tokenId", tokenID)
	w = httptest.NewRecorder()
	testHandler.RevokeAgentToken(w, req)
	if w.Code != http.StatusNoContent {
		t.Fatalf("revoke = %d: %s", w.Code, w.Body.String())
	}
	if code := tokenStatus(t, raw, "?workspace_id="+testWorkspaceID); code != http.StatusUnauthorized {
		t.Fatalf("revoked token still authenticates: %d", code)
	}

	// revoking another agent's token id through this agent's route is 404,
	// and leaves that token live.
	other := createHandlerTestAgent(t, "M983 http other agent", []byte(`{}`))
	t.Cleanup(func() {
		_, _ = testPool.Exec(context.Background(), `DELETE FROM agent_token WHERE agent_id=$1`, other)
	})
	otherRaw := mintTestAgentToken(t, other)
	otherID := tokenRowID(t, otherRaw)
	req = withURLParams(tokenRequest("DELETE", agent, nil), "id", agent, "tokenId", otherID)
	w = httptest.NewRecorder()
	testHandler.RevokeAgentToken(w, req)
	if w.Code != http.StatusNotFound {
		t.Fatalf("revoke another agent's token = %d: %s", w.Code, w.Body.String())
	}
	if code := tokenStatus(t, otherRaw, "?workspace_id="+testWorkspaceID); code != http.StatusOK {
		t.Fatalf("cross-agent revoke killed the other token: %d", code)
	}

	// machine credentials may not mint another durable credential.
	machineReq := tokenRequest("POST", agent, map[string]any{"name": "x"})
	machineReq.Header.Set("X-Actor-Source", "agent_token")
	machineReq.Header.Set("X-Agent-ID", agent)
	w = httptest.NewRecorder()
	testHandler.CreateAgentToken(w, machineReq)
	if w.Code != http.StatusForbidden {
		t.Fatalf("agent token minted a token: %d %s", w.Code, w.Body.String())
	}
}

// TestMintAgentTokenRequiresHumanActor pins the escalation guard: an agent
// credential may not mint another durable machine credential, and a request
// that carries no human identity is 401.
func TestMintAgentTokenRequiresHumanActor(t *testing.T) {
	if testHandler == nil || testPool == nil {
		t.Skip("database not available")
	}
	agent := createHandlerTestAgent(t, "M983 mint actor agent", []byte(`{}`))
	t.Cleanup(func() {
		_, _ = testPool.Exec(context.Background(), `DELETE FROM agent_token WHERE agent_id=$1`, agent)
	})

	cases := []struct {
		name  string
		setup func(*http.Request)
		want  int
	}{
		{"human member", func(*http.Request) {}, http.StatusCreated},
		{"agent token acting for owner", func(r *http.Request) {
			r.Header.Set("X-Actor-Source", "agent_token")
			r.Header.Set("X-Agent-ID", agent)
			r.Header.Del("X-User-ID")
		}, http.StatusForbidden},
		{"no identity", func(r *http.Request) {
			r.Header.Del("X-User-ID")
		}, http.StatusUnauthorized},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := tokenRequest("POST", agent, map[string]any{"name": "ci"})
			tc.setup(req)
			w := httptest.NewRecorder()
			testHandler.CreateAgentToken(w, req)
			if w.Code != tc.want {
				t.Fatalf("mint = %d: %s, want %d", w.Code, w.Body.String(), tc.want)
			}
		})
	}
}

// TestAgentTokenListAndRevokeNeedManage pins the authorization: only the agent
// owner or a workspace admin may list or revoke; a plain member sees 403 and
// a failed revoke leaves the token live.
func TestAgentTokenListAndRevokeNeedManage(t *testing.T) {
	if testHandler == nil || testPool == nil {
		t.Skip("database not available")
	}
	member := dbfx.User(t, "agent token member", "at-member-"+workflowTestSuffix()+"@example.invalid")
	dbfx.Member(t, testWorkspaceID, member, "member")
	agent := createHandlerTestAgent(t, "M983 manage agent", []byte(`{}`))
	t.Cleanup(func() {
		_, _ = testPool.Exec(context.Background(), `DELETE FROM agent_token WHERE agent_id=$1`, agent)
	})
	raw := mintTestAgentToken(t, agent)
	tokenID := tokenRowID(t, raw)

	// plain member: list 403, revoke 403, token still live.
	req := tokenRequest("GET", agent, nil)
	req.Header.Set("X-User-ID", member)
	w := httptest.NewRecorder()
	testHandler.ListAgentTokens(w, req)
	if w.Code != http.StatusForbidden {
		t.Fatalf("member list = %d: %s", w.Code, w.Body.String())
	}
	req = withURLParams(tokenRequest("DELETE", agent, nil), "id", agent, "tokenId", tokenID)
	req.Header.Set("X-User-ID", member)
	w = httptest.NewRecorder()
	testHandler.RevokeAgentToken(w, req)
	if w.Code != http.StatusForbidden {
		t.Fatalf("member revoke = %d: %s", w.Code, w.Body.String())
	}
	if code := tokenStatus(t, raw, "?workspace_id="+testWorkspaceID); code != http.StatusOK {
		t.Fatalf("failed revoke killed the token: %d", code)
	}

	// owner: list returns only this agent's tokens.
	otherAgent := createHandlerTestAgent(t, "M983 manage other agent", []byte(`{}`))
	t.Cleanup(func() {
		_, _ = testPool.Exec(context.Background(), `DELETE FROM agent_token WHERE agent_id=$1`, otherAgent)
	})
	otherRaw := mintTestAgentToken(t, otherAgent)
	req = tokenRequest("GET", agent, nil)
	w = httptest.NewRecorder()
	testHandler.ListAgentTokens(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("owner list = %d: %s", w.Code, w.Body.String())
	}
	var listed struct {
		Tokens []AgentTokenResponse `json:"tokens"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &listed); err != nil {
		t.Fatalf("decode list: %v", err)
	}
	for _, tok := range listed.Tokens {
		if tok.AgentID != agent {
			t.Fatalf("listing leaked another agent's token: %+v", tok)
		}
		if tok.TokenPrefix == otherRaw[:12] {
			t.Fatalf("listing leaked the other agent's prefix")
		}
	}
	if len(listed.Tokens) == 0 {
		t.Fatal("owner list returned no tokens")
	}

	// owner: revoke 204.
	req = withURLParams(tokenRequest("DELETE", agent, nil), "id", agent, "tokenId", tokenID)
	w = httptest.NewRecorder()
	testHandler.RevokeAgentToken(w, req)
	if w.Code != http.StatusNoContent {
		t.Fatalf("owner revoke = %d: %s", w.Code, w.Body.String())
	}
}

// TestAgentTokenMiddlewareLifecycle proves the middleware path: a live token
// authenticates, a conflicting workspace selector is 403, a revoked token is
// 401, and an expired token is 401.
func TestAgentTokenMiddlewareLifecycle(t *testing.T) {
	if testHandler == nil || testPool == nil {
		t.Skip("database not available")
	}
	agent := createHandlerTestAgent(t, "M983 middleware agent", []byte(`{}`))
	t.Cleanup(func() {
		_, _ = testPool.Exec(context.Background(), `DELETE FROM agent_token WHERE agent_id=$1`, agent)
	})
	raw := mintTestAgentToken(t, agent)
	if code := tokenStatus(t, raw, "?workspace_id="+testWorkspaceID); code != http.StatusOK {
		t.Fatalf("fresh token status = %d, want 200", code)
	}
	// A selector naming another workspace is refused.
	if code := tokenStatus(t, raw, "?workspace_id=11111111-1111-1111-1111-111111111111"); code != http.StatusForbidden {
		t.Fatalf("mismatched workspace selector status = %d, want 403", code)
	}
	if _, err := testHandler.Queries.RevokeAgentToken(t.Context(), db.RevokeAgentTokenParams{
		ID:      mustUUID(t, tokenRowID(t, raw)),
		AgentID: mustUUID(t, agent),
	}); err != nil {
		t.Fatalf("revoke: %v", err)
	}
	if code := tokenStatus(t, raw, "?workspace_id="+testWorkspaceID); code != http.StatusUnauthorized {
		t.Fatalf("revoked token status = %d, want 401", code)
	}
	// An expired token is refused too.
	expired := mintTestAgentToken(t, agent)
	if _, err := testPool.Exec(t.Context(), `UPDATE agent_token SET expires_at = now() - interval '1 second' WHERE token_hash=$1`, auth.HashToken(expired)); err != nil {
		t.Fatalf("expire token: %v", err)
	}
	if code := tokenStatus(t, expired, "?workspace_id="+testWorkspaceID); code != http.StatusUnauthorized {
		t.Fatalf("expired token status = %d, want 401", code)
	}
}

// TestAgentTokenResolveActorAttribution: a mag_ request acts as its agent,
// not as the human issuer recorded on the row.
func TestAgentTokenResolveActorAttribution(t *testing.T) {
	if testHandler == nil || testPool == nil {
		t.Skip("database not available")
	}
	agent := createHandlerTestAgent(t, "M983 attr agent", []byte(`{}`))
	t.Cleanup(func() {
		_, _ = testPool.Exec(context.Background(), `DELETE FROM agent_token WHERE agent_id=$1`, agent)
	})
	raw := mintTestAgentToken(t, agent)
	req := httptest.NewRequest("GET", "/api/agents/"+agent+"/tokens", nil)
	req.Header.Set("Authorization", "Bearer "+raw)
	req.Header.Set("X-Actor-Source", "agent_token")
	req.Header.Set("X-Agent-ID", agent)
	req.Header.Set("X-User-ID", testUserID)
	actorType, actorID := testHandler.resolveActor(req, testUserID, testWorkspaceID)
	if actorType != "agent" {
		t.Fatalf("actor type = %q, want agent", actorType)
	}
	if actorID != agent {
		t.Fatalf("actor id = %s, want %s", actorID, agent)
	}
}

// TestCreateAgentTokenAdminScopeOwnerOnly pins M-1145's mint rule: scope
// "admin" is stored on the row, shown as admin_scope, accepted only from a
// workspace owner, and any other scope value is a 400. A plain token keeps
// admin_scope false, so existing tokens stay workers.
func TestCreateAgentTokenAdminScopeOwnerOnly(t *testing.T) {
	if testHandler == nil || testPool == nil {
		t.Skip("database not available")
	}
	agent := createHandlerTestAgent(t, "M1145 admin scope agent", []byte(`{}`))
	t.Cleanup(func() {
		_, _ = testPool.Exec(context.Background(), `DELETE FROM agent_token WHERE agent_id=$1`, agent)
	})
	mint := func(req *http.Request) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		testHandler.CreateAgentToken(w, req)
		return w
	}
	type minted struct {
		Token      string `json:"token"`
		AdminScope bool   `json:"admin_scope"`
	}

	w := mint(tokenRequest("POST", agent, map[string]any{"name": "worker"}))
	if w.Code != http.StatusCreated {
		t.Fatalf("plain mint = %d: %s", w.Code, w.Body.String())
	}
	var worker minted
	_ = json.Unmarshal(w.Body.Bytes(), &worker)
	if worker.AdminScope {
		t.Fatal("plain token reported admin_scope=true")
	}

	w = mint(tokenRequest("POST", agent, map[string]any{"name": "admin-ci", "scope": "admin"}))
	if w.Code != http.StatusCreated {
		t.Fatalf("admin mint = %d: %s", w.Code, w.Body.String())
	}
	var admin minted
	_ = json.Unmarshal(w.Body.Bytes(), &admin)
	if !admin.AdminScope || !strings.HasPrefix(admin.Token, "mag_") {
		t.Fatalf("admin mint response = %+v, want admin_scope true and a mag_ token", admin)
	}
	var stored bool
	if err := testPool.QueryRow(t.Context(), `SELECT admin_scope FROM agent_token WHERE token_hash=$1`, auth.HashToken(admin.Token)).Scan(&stored); err != nil || !stored {
		t.Fatalf("stored admin_scope = %v (err %v), want true", stored, err)
	}

	w = mint(tokenRequest("POST", agent, map[string]any{"name": "x", "scope": "superuser"}))
	if w.Code != http.StatusBadRequest {
		t.Fatalf("unknown scope = %d, want 400", w.Code)
	}

	memberID := dbfx.User(t, "M1145 member", "m1145-member@example.test")
	dbfx.Member(t, testWorkspaceID, memberID, "member")
	req := withURLParam(newRequestAs(memberID, "POST", "/api/agents/"+agent+"/tokens", map[string]any{"name": "x", "scope": "admin"}), "id", agent)
	w = mint(req)
	if w.Code != http.StatusForbidden {
		t.Fatalf("non-owner admin mint = %d, want 403", w.Code)
	}
}
