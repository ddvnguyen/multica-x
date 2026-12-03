package handler

// M-684 S2: the write → claim path, end to end and against a database. The
// pure tests cover decoding and merging; these prove the PATCH persists what it
// accepts, that an omitted field is left alone and null clears it, that a bad
// value is refused before it can be stored, and that a claim carries the merged
// result.
//
// They need Postgres with migrations applied, so CI's backend-test-db is where
// they run; locally they skip when the database is unavailable.

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/multica-ai/multica/server/internal/testutil"
	"github.com/multica-ai/multica/server/pkg/sessionpolicy"
)

// patchRuntimeSessionPolicy PATCHes /api/runtimes/:id as actorID and returns the
// recorder, mirroring patchRuntimeCustomName for the session-policy field.
func patchRuntimeSessionPolicy(actorID, runtimeID string, body map[string]any) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	req := newRequestAs(actorID, http.MethodPatch, "/api/runtimes/"+runtimeID, body)
	req = withURLParam(req, "runtimeId", runtimeID)
	testHandler.UpdateAgentRuntime(w, req)
	return w
}

func readRuntimeSessionPolicy(t *testing.T, runtimeID string) *sessionpolicy.Policy {
	t.Helper()
	var raw []byte
	if err := testPool.QueryRow(context.Background(),
		`SELECT session_policy FROM agent_runtime WHERE id = $1`, runtimeID).Scan(&raw); err != nil {
		t.Fatalf("read runtime session_policy: %v", err)
	}
	policy, err := sessionpolicy.Decode(raw)
	if err != nil {
		t.Fatalf("decode stored runtime session_policy %q: %v", raw, err)
	}
	return policy
}

func TestUpdateAgentRuntime_SessionPolicySetOmittedNull(t *testing.T) {
	if testHandler == nil {
		t.Skip("database not available")
	}
	runtimeID, ownerID, _ := runtimeVisibilityFixture(t)

	// Set: an object replaces the runtime level.
	w := patchRuntimeSessionPolicy(ownerID, runtimeID, map[string]any{
		"session_policy": map[string]any{
			"policy":                  "always_new",
			"resume_max_idle_minutes": 15,
			"context_ceiling_tokens":  150000,
		},
	})
	if w.Code != http.StatusOK {
		t.Fatalf("PATCH set: expected 200, got %d: %s", w.Code, w.Body.String())
	}
	stored := readRuntimeSessionPolicy(t, runtimeID)
	if stored == nil || stored.Policy == nil || *stored.Policy != sessionpolicy.PolicyAlwaysNew {
		t.Fatalf("stored policy = %+v, want always_new", stored)
	}
	if stored.ResumeMaxIdleMinutes == nil || *stored.ResumeMaxIdleMinutes != 15 {
		t.Fatalf("stored idle = %v, want 15", stored.ResumeMaxIdleMinutes)
	}

	// The response shows the same value the claim would apply.
	var resp AgentRuntimeResponse
	if err := json.NewDecoder(w.Body).Decode(&resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if resp.SessionPolicy == nil {
		t.Fatal("response omitted session_policy after it was set")
	}

	// Omitted: a PATCH that does not name the field must leave it alone.
	w = patchRuntimeSessionPolicy(ownerID, runtimeID, map[string]any{"custom_name": "keep my policy"})
	if w.Code != http.StatusOK {
		t.Fatalf("PATCH omitted: expected 200, got %d: %s", w.Code, w.Body.String())
	}
	stored = readRuntimeSessionPolicy(t, runtimeID)
	if stored == nil || stored.Policy == nil || *stored.Policy != sessionpolicy.PolicyAlwaysNew {
		t.Fatalf("omitted field changed the stored policy: %+v", stored)
	}

	// Null: clears the runtime level back to inherited.
	w = patchRuntimeSessionPolicy(ownerID, runtimeID, map[string]any{"session_policy": nil})
	if w.Code != http.StatusOK {
		t.Fatalf("PATCH null: expected 200, got %d: %s", w.Code, w.Body.String())
	}
	if stored = readRuntimeSessionPolicy(t, runtimeID); stored != nil {
		t.Fatalf("null did not clear the runtime level: %+v", stored)
	}
}

func TestUpdateAgentRuntime_SessionPolicyInvalidRejected(t *testing.T) {
	if testHandler == nil {
		t.Skip("database not available")
	}
	runtimeID, ownerID, _ := runtimeVisibilityFixture(t)

	for name, policy := range map[string]any{
		"unknown enum":    map[string]any{"policy": "sometimes"},
		"unknown field":   map[string]any{"resume_max_idle_minute": 5},
		"zero ceiling":    map[string]any{"context_ceiling_tokens": 0},
		"compact above":   map[string]any{"auto_compact_tokens": 200000, "context_ceiling_tokens": 150000},
		"wrong json type": "always_new",
	} {
		t.Run(name, func(t *testing.T) {
			w := patchRuntimeSessionPolicy(ownerID, runtimeID, map[string]any{"session_policy": policy})
			if w.Code != http.StatusBadRequest {
				t.Fatalf("expected 400, got %d: %s", w.Code, w.Body.String())
			}
			if stored := readRuntimeSessionPolicy(t, runtimeID); stored != nil {
				t.Fatalf("rejected value was stored anyway: %+v", stored)
			}
		})
	}
}

func TestUpdateAgent_SessionPolicyValidated(t *testing.T) {
	if testHandler == nil {
		t.Skip("database not available")
	}
	agentID, ownerID := allowlistFixture(t)

	// A bad policy inside runtime_config is refused, and the stored config is
	// left as it was — otherwise the value would be written and then silently
	// dropped at claim time.
	w := httptest.NewRecorder()
	testHandler.UpdateAgent(w, withURLParam(newRequestAs(
		ownerID, http.MethodPut, "/api/agents/"+agentID,
		map[string]any{
			"runtime_config": map[string]any{
				"session_policy": map[string]any{"policy": "nope"},
			},
		},
	), "id", agentID))
	if w.Code != http.StatusBadRequest {
		t.Fatalf("agent PATCH bad policy: expected 400, got %d: %s", w.Code, w.Body.String())
	}
	var storedConfig []byte
	if err := testPool.QueryRow(context.Background(),
		`SELECT runtime_config FROM agent WHERE id = $1`, agentID).Scan(&storedConfig); err != nil {
		t.Fatalf("read agent runtime_config: %v", err)
	}
	var config struct {
		SessionPolicy json.RawMessage `json:"session_policy"`
	}
	if err := json.Unmarshal(storedConfig, &config); err != nil {
		t.Fatalf("decode stored runtime_config: %v", err)
	}
	if len(config.SessionPolicy) != 0 {
		t.Fatalf("rejected policy was stored: %s", config.SessionPolicy)
	}
}

func TestClaimTask_CarriesMergedSessionPolicy(t *testing.T) {
	if testHandler == nil {
		t.Skip("database not available")
	}
	ctx := context.Background()
	agentID, runtimeID, _ := createRuntimeGuardAgent(t, ctx)

	// Runtime sets the policy fields an agent may later override in part. Each
	// level has to be valid on its own (auto-compact <= ceiling), so the clamp
	// below is exercised by the agent lowering the ceiling after the merge.
	if _, err := testPool.Exec(ctx, `
		UPDATE agent_runtime SET session_policy = $2 WHERE id = $1
	`, runtimeID, `{"policy":"always_resume","resume_max_idle_minutes":5,"context_ceiling_tokens":264000,"auto_compact_tokens":200000}`); err != nil {
		t.Fatalf("seed runtime policy: %v", err)
	}
	// The agent overrides three of them and inherits the rest.
	if _, err := testPool.Exec(ctx, `
		UPDATE agent SET runtime_config = $2 WHERE id = $1
	`, agentID, `{"session_policy":{"policy":"always_new","cache_write_policy":"1h","context_ceiling_tokens":150000}}`); err != nil {
		t.Fatalf("seed agent policy: %v", err)
	}

	issueID := dbfx.Issue(t, "session policy claim fixture", testutil.Cols{"status": "in_progress"})
	if _, err := testPool.Exec(ctx, `
		INSERT INTO agent_task_queue (agent_id, runtime_id, issue_id, status, priority)
		VALUES ($1, $2, $3, 'queued', 0)
	`, agentID, runtimeID, issueID); err != nil {
		t.Fatalf("enqueue task: %v", err)
	}

	w := httptest.NewRecorder()
	req := newOwnerDaemonRequest("POST", "/api/daemon/runtimes/"+runtimeID+"/claim", nil)
	req = withURLParam(req, "runtimeId", runtimeID)
	testHandler.ClaimTaskByRuntime(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("claim: expected 200, got %d: %s", w.Code, w.Body.String())
	}
	var resp struct {
		Task struct {
			EffectiveSessionPolicy *sessionpolicy.Policy `json:"effective_session_policy"`
		} `json:"task"`
	}
	if err := json.NewDecoder(w.Body).Decode(&resp); err != nil {
		t.Fatalf("decode claim: %v", err)
	}
	policy := resp.Task.EffectiveSessionPolicy
	if policy == nil {
		t.Fatal("claim carried no effective_session_policy")
	}
	if policy.Policy == nil || *policy.Policy != sessionpolicy.PolicyAlwaysNew {
		t.Fatalf("policy = %v, want the agent's always_new", policy.Policy)
	}
	if policy.CacheWritePolicy == nil || *policy.CacheWritePolicy != sessionpolicy.CacheWrite1h {
		t.Fatalf("cache = %v, want the agent's 1h", policy.CacheWritePolicy)
	}
	// Inherited from the runtime, not lost to the agent override.
	if policy.ResumeMaxIdleMinutes == nil || *policy.ResumeMaxIdleMinutes != 5 {
		t.Fatalf("idle = %v, want the runtime's 5", policy.ResumeMaxIdleMinutes)
	}
	// Clamped after the merge: 200000 auto-compact against a 150000 ceiling.
	if policy.AutoCompact() != 150000 {
		t.Fatalf("auto-compact = %d, want the 150000 ceiling", policy.AutoCompact())
	}
	if policy.ForkWhenWarm == nil || *policy.ForkWhenWarm {
		t.Fatalf("fork_when_warm = %v, want false for always_new", policy.ForkWhenWarm)
	}
}

// TestUpdateAgent_SessionPolicyFieldMergesAndResets covers the dedicated
// tri-state agent field (S2b): it is stored inside runtime_config so the claim
// path reads one place, but a write must never round-trip — and therefore must
// never clobber — the rest of that object.
func TestUpdateAgent_SessionPolicyFieldMergesAndResets(t *testing.T) {
	if testHandler == nil {
		t.Skip("database not available")
	}
	ctx := context.Background()
	agentID, ownerID := allowlistFixture(t)

	if _, err := testPool.Exec(ctx,
		`UPDATE agent SET runtime_config = $2 WHERE id = $1`,
		agentID, `{"gateway":{"token":"keep-me"},"model_override":"m"}`); err != nil {
		t.Fatalf("seed runtime_config: %v", err)
	}
	readConfig := func() map[string]json.RawMessage {
		t.Helper()
		var raw []byte
		if err := testPool.QueryRow(ctx,
			`SELECT runtime_config FROM agent WHERE id = $1`, agentID).Scan(&raw); err != nil {
			t.Fatalf("read agent runtime_config: %v", err)
		}
		var config map[string]json.RawMessage
		if err := json.Unmarshal(raw, &config); err != nil {
			t.Fatalf("decode runtime_config: %v", err)
		}
		return config
	}
	patch := func(policy any) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		testHandler.UpdateAgent(w, withURLParam(newRequestAs(
			ownerID, http.MethodPut, "/api/agents/"+agentID,
			map[string]any{"session_policy": policy},
		), "id", agentID))
		return w
	}

	w := patch(map[string]any{"policy": "always_new", "cache_write_policy": "1h"})
	if w.Code != http.StatusOK {
		t.Fatalf("set: expected 200, got %d: %s", w.Code, w.Body.String())
	}
	var resp AgentResponse
	if err := json.NewDecoder(w.Body).Decode(&resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if resp.SessionPolicy == nil || resp.SessionPolicy.Policy == nil || *resp.SessionPolicy.Policy != sessionpolicy.PolicyAlwaysNew {
		t.Fatalf("response session_policy = %+v, want always_new", resp.SessionPolicy)
	}
	config := readConfig()
	if compactJSON(config["gateway"]) != `{"token":"keep-me"}` || compactJSON(config["model_override"]) != `"m"` {
		t.Fatalf("sibling keys were clobbered: %v", config)
	}
	stored, err := sessionpolicy.FromAgentConfig(encodeRuntimeConfigForTest(t, config))
	if err != nil || stored == nil || stored.CacheWritePolicy == nil || *stored.CacheWritePolicy != sessionpolicy.CacheWrite1h {
		t.Fatalf("stored agent policy = %+v, %v", stored, err)
	}

	// An invalid value is refused and the stored override is untouched.
	if w := patch(map[string]any{"policy": "sometimes"}); w.Code != http.StatusBadRequest {
		t.Fatalf("invalid: expected 400, got %d: %s", w.Code, w.Body.String())
	}
	stored, _ = sessionpolicy.FromAgentConfig(encodeRuntimeConfigForTest(t, readConfig()))
	if stored == nil || stored.Policy == nil || *stored.Policy != sessionpolicy.PolicyAlwaysNew {
		t.Fatalf("rejected value changed the stored policy: %+v", stored)
	}

	// Null resets the whole override; the siblings stay.
	w = patch(nil)
	if w.Code != http.StatusOK {
		t.Fatalf("reset: expected 200, got %d: %s", w.Code, w.Body.String())
	}
	var resetResp AgentResponse
	if err := json.NewDecoder(w.Body).Decode(&resetResp); err != nil {
		t.Fatalf("decode reset response: %v", err)
	}
	if resetResp.SessionPolicy != nil {
		t.Fatalf("reset response still carries an override: %+v", resetResp.SessionPolicy)
	}
	config = readConfig()
	if _, present := config["session_policy"]; present {
		t.Fatalf("reset left session_policy stored: %v", config)
	}
	if compactJSON(config["gateway"]) != `{"token":"keep-me"}` {
		t.Fatalf("reset dropped a sibling key: %v", config)
	}
}

func encodeRuntimeConfigForTest(t *testing.T, config map[string]json.RawMessage) []byte {
	t.Helper()
	raw, err := json.Marshal(config)
	if err != nil {
		t.Fatalf("encode runtime_config: %v", err)
	}
	return raw
}

func compactJSON(b []byte) string {
	var v any
	if err := json.Unmarshal(b, &v); err != nil {
		return string(b)
	}
	out, err := json.Marshal(v)
	if err != nil {
		return string(b)
	}
	return string(out)
}
