package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/multica-ai/multica/server/internal/featureflags"
	"github.com/multica-ai/multica/server/internal/testutil"
)

func TestMMXCreateAgentSubtype(t *testing.T) {
	cases := []struct {
		raw  string
		want string
		ok   bool
	}{
		{"", "agent", true},
		{"agent", "agent", true},
		{"role", "role", true},
		{"external", "external", true},
		{"bot", "", false},
	}
	for _, tc := range cases {
		rec := httptest.NewRecorder()
		got, ok := mmxCreateAgentSubtype(rec, tc.raw)
		if ok != tc.ok || got != tc.want {
			t.Fatalf("mmxCreateAgentSubtype(%q) = (%q, %v), want (%q, %v)", tc.raw, got, ok, tc.want, tc.ok)
		}
		if !tc.ok && rec.Code != http.StatusBadRequest {
			t.Fatalf("mmxCreateAgentSubtype(%q) status = %d, want 400", tc.raw, rec.Code)
		}
	}
}

func TestValidateExternalAgentUpdate(t *testing.T) {
	// Display metadata updates are allowed.
	rec := httptest.NewRecorder()
	name := "Gemini (Cloud) v2"
	ok := validateExternalAgentUpdate(rec, UpdateAgentRequest{Name: &name}, map[string]json.RawMessage{
		"name":            json.RawMessage(`"Gemini (Cloud) v2"`),
		"description":     json.RawMessage(`"updated"`),
		"visibility":      json.RawMessage(`"workspace"`),
		"permission_mode": json.RawMessage(`"workspace"`),
	})
	if !ok {
		t.Fatalf("expected display metadata update to succeed, got status %d body %s", rec.Code, rec.Body.String())
	}

	// Same subtype value is allowed as a no-op.
	ext := "external"
	rec = httptest.NewRecorder()
	if !validateExternalAgentUpdate(rec, UpdateAgentRequest{Subtype: &ext}, map[string]json.RawMessage{
		"subtype": json.RawMessage(`"external"`),
	}) {
		t.Fatalf("expected subtype=external no-op to succeed, got status %d body %s", rec.Code, rec.Body.String())
	}

	// Changing subtype away from external is rejected.
	agentSub := "agent"
	rec = httptest.NewRecorder()
	if validateExternalAgentUpdate(rec, UpdateAgentRequest{Subtype: &agentSub}, map[string]json.RawMessage{
		"subtype": json.RawMessage(`"agent"`),
	}) || rec.Code != http.StatusBadRequest {
		t.Fatalf("expected subtype change to fail with 400, got ok/status=%d", rec.Code)
	}

	// Every forbidden runtime/model/tier/role/secret field is rejected.
	for _, field := range externalForbiddenFields {
		rec = httptest.NewRecorder()
		if validateExternalAgentUpdate(rec, UpdateAgentRequest{}, map[string]json.RawMessage{
			field: json.RawMessage(`"x"`),
		}) || rec.Code != http.StatusBadRequest {
			t.Fatalf("expected forbidden field %q to fail with 400, got status %d", field, rec.Code)
		}
	}
}

func TestExternalAgentRoundtrip(t *testing.T) {
	if testHandler == nil {
		t.Skip("database not available")
	}
	// External agents are NOT gated behind the Role feature flag.
	withFeatureFlag(t, testHandler, featureflags.AgentRoleType, false)

	name := roleTestName("Gemini (Cloud)")
	created := testutil.Decode[AgentResponse](t, testHandler.CreateAgent,
		newRequest(http.MethodPost, "/api/agents", map[string]any{
			"name":       name,
			"subtype":    "external",
			"visibility": "workspace",
		}), http.StatusCreated)
	cleanupCreatedAgent(t, created.ID)

	if created.Subtype != "external" {
		t.Fatalf("subtype = %q, want external", created.Subtype)
	}
	if created.RuntimeMode != "cloud" {
		t.Fatalf("runtime_mode = %q, want cloud", created.RuntimeMode)
	}
	if created.RuntimeBound {
		t.Fatal("runtime_bound = true, want false")
	}
	if created.NeedsSetup {
		t.Fatal("needs_setup = true, want false")
	}

	var rtValid, tierRoleValid, implValid bool
	if err := testPool.QueryRow(context.Background(),
		`SELECT runtime_id IS NOT NULL, tier_role IS NOT NULL, implements_role_id IS NOT NULL FROM agent WHERE id = $1`,
		created.ID,
	).Scan(&rtValid, &tierRoleValid, &implValid); err != nil {
		t.Fatalf("query created external agent: %v", err)
	}
	if rtValid || tierRoleValid || implValid {
		t.Fatalf("unexpected non-null columns: runtime_id=%v tier_role=%v implements_role_id=%v", rtValid, tierRoleValid, implValid)
	}

	// Duplicate name returns HTTP 409.
	testutil.Call(t, testHandler.CreateAgent,
		newRequest(http.MethodPost, "/api/agents", map[string]any{
			"name":       name,
			"subtype":    "external",
			"visibility": "workspace",
		})).Want(http.StatusConflict)

	// Forbidden fields return HTTP 400 on create.
	for _, field := range []string{"runtime_id", "model", "tier_role", "implements_role_id", "custom_env", "skill_ids"} {
		testutil.Call(t, testHandler.CreateAgent,
			newRequest(http.MethodPost, "/api/agents", map[string]any{
				"name":    roleTestName("ext-bad-" + field),
				"subtype": "external",
				field:     "bad",
			})).Want(http.StatusBadRequest)
	}

	// GetAgent roundtrip.
	got := readRoleTestAgent(t, created.ID)
	if got.Subtype != "external" || got.RuntimeBound || got.NeedsSetup {
		t.Fatalf("get external agent: subtype=%q runtime_bound=%v needs_setup=%v", got.Subtype, got.RuntimeBound, got.NeedsSetup)
	}

	// UpdateAgent allows display metadata, rejects runtime/subtype changes.
	updated := updateAgentResponse(t, created.ID, map[string]any{
		"description": "Cloud Gemini identity",
	})
	if updated.Description != "Cloud Gemini identity" || updated.Subtype != "external" {
		t.Fatalf("updated external agent: desc=%q subtype=%q", updated.Description, updated.Subtype)
	}
	testutil.Call(t, testHandler.UpdateAgent,
		withURLParam(newRequest(http.MethodPut, "/api/agents/"+created.ID, map[string]any{
			"subtype": "agent",
		}), "id", created.ID)).Want(http.StatusBadRequest)
	testutil.Call(t, testHandler.UpdateAgent,
		withURLParam(newRequest(http.MethodPut, "/api/agents/"+created.ID, map[string]any{
			"runtime_id": testRuntimeID,
		}), "id", created.ID)).Want(http.StatusBadRequest)

	// AC3: Minting a mag_ token works on an external agent.
	tok := testutil.Decode[CreateAgentTokenResponse](t, testHandler.CreateAgentToken,
		withURLParam(newRequest(http.MethodPost, "/api/agents/"+created.ID+"/tokens", map[string]any{
			"name": "mcp-test-token",
		}), "id", created.ID), http.StatusCreated)
	if !strings.HasPrefix(tok.Token, "mag_") {
		t.Fatalf("expected mag_ token prefix, got %q", tok.Token)
	}
}
