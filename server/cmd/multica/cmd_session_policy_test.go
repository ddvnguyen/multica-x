package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/spf13/cobra"
)

func newSessionPolicyTestCmd(serverURL, output string) *cobra.Command {
	cmd := &cobra.Command{Use: "session-policy"}
	cmd.Flags().String("server-url", "", "")
	cmd.Flags().String("workspace-id", "", "")
	cmd.Flags().String("profile", "", "")
	addSessionPolicyFlags(cmd)
	_ = cmd.Flags().Set("server-url", serverURL)
	_ = cmd.Flags().Set("workspace-id", "ws-1")
	_ = cmd.Flags().Set("output", output)
	return cmd
}

func TestRuntimeSessionPolicyReadShowsStoredAndEffective(t *testing.T) {
	redirectTestHome(t, t.TempDir())
	t.Setenv("MULTICA_TOKEN", "test-token")

	requests := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		if r.Method != http.MethodGet || r.URL.Path != "/api/runtimes" {
			t.Fatalf("unexpected request %s %s", r.Method, r.URL.Path)
		}
		_ = json.NewEncoder(w).Encode([]map[string]any{{
			"id": "rt-1",
			"session_policy": map[string]any{
				"policy": "always_new",
			},
		}})
	}))
	defer srv.Close()

	cmd := newSessionPolicyTestCmd(srv.URL, "table")
	out, err := captureRuntimeStdout(t, func() error {
		return runRuntimeSessionPolicy(cmd, []string{"rt-1"})
	})
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if requests != 1 {
		t.Fatalf("requests = %d, want a single read", requests)
	}
	if !strings.Contains(out, "always_new") {
		t.Fatalf("stored policy missing from output:\n%s", out)
	}
	// The effective column carries the built-in the runtime did not override.
	if !strings.Contains(out, "resume_max_idle_minutes") || !strings.Contains(out, "60") {
		t.Fatalf("effective defaults missing from output:\n%s", out)
	}
}

func TestRuntimeSessionPolicySetMergesIntoStoredLevel(t *testing.T) {
	redirectTestHome(t, t.TempDir())
	t.Setenv("MULTICA_TOKEN", "test-token")

	var patched map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/runtimes":
			_ = json.NewEncoder(w).Encode([]map[string]any{{
				"id": "rt-1",
				"session_policy": map[string]any{
					"policy":             "resume_within_window",
					"cache_write_policy": "5m",
				},
			}})
		case r.Method == http.MethodPatch && r.URL.Path == "/api/runtimes/rt-1":
			if err := json.NewDecoder(r.Body).Decode(&patched); err != nil {
				t.Fatalf("decode patch: %v", err)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":             "rt-1",
				"session_policy": patched["session_policy"],
			})
		default:
			t.Fatalf("unexpected request %s %s", r.Method, r.URL.Path)
		}
	}))
	defer srv.Close()

	cmd := newSessionPolicyTestCmd(srv.URL, "json")
	if err := cmd.Flags().Set("cache-write-policy", "1h"); err != nil {
		t.Fatal(err)
	}
	if _, err := captureRuntimeStdout(t, func() error {
		return runRuntimeSessionPolicy(cmd, []string{"rt-1"})
	}); err != nil {
		t.Fatalf("run: %v", err)
	}

	policy, ok := patched["session_policy"].(map[string]any)
	if !ok {
		t.Fatalf("patch body = %#v, want an object", patched)
	}
	if policy["cache_write_policy"] != "1h" {
		t.Fatalf("cache_write_policy = %v, want 1h", policy["cache_write_policy"])
	}
	// A one-field write must not wipe the other stored fields.
	if policy["policy"] != "resume_within_window" {
		t.Fatalf("policy = %v, want the stored value kept", policy["policy"])
	}
}

func TestRuntimeSessionPolicyResetSendsNull(t *testing.T) {
	redirectTestHome(t, t.TempDir())
	t.Setenv("MULTICA_TOKEN", "test-token")

	patched := map[string]any{"present": false}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/runtimes":
			_ = json.NewEncoder(w).Encode([]map[string]any{{
				"id":             "rt-1",
				"session_policy": map[string]any{"policy": "always_new"},
			}})
		case r.Method == http.MethodPatch && r.URL.Path == "/api/runtimes/rt-1":
			body := map[string]any{}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Fatalf("decode patch: %v", err)
			}
			value, present := body["session_policy"]
			patched = map[string]any{"present": present, "value": value}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":             "rt-1",
				"session_policy": nil,
			})
		default:
			t.Fatalf("unexpected request %s %s", r.Method, r.URL.Path)
		}
	}))
	defer srv.Close()

	cmd := newSessionPolicyTestCmd(srv.URL, "table")
	if err := cmd.Flags().Set("reset", "true"); err != nil {
		t.Fatal(err)
	}
	if _, err := captureRuntimeStdout(t, func() error {
		return runRuntimeSessionPolicy(cmd, []string{"rt-1"})
	}); err != nil {
		t.Fatalf("run: %v", err)
	}

	if patched["present"] != true {
		t.Fatalf("session_policy was absent from the reset patch: %#v", patched)
	}
	if patched["value"] != nil {
		t.Fatalf("session_policy = %#v, want null", patched["value"])
	}
}

func TestAgentSessionPolicySetAndReset(t *testing.T) {
	redirectTestHome(t, t.TempDir())
	t.Setenv("MULTICA_TOKEN", "test-token")

	var patches []map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/agents/a-1":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":             "a-1",
				"runtime_id":     "rt-1",
				"session_policy": map[string]any{"policy": "fork_on_new_thread"},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/api/runtimes":
			_ = json.NewEncoder(w).Encode([]map[string]any{{
				"id":             "rt-1",
				"session_policy": map[string]any{"cache_write_policy": "1h"},
			}})
		case r.Method == http.MethodPatch && r.URL.Path == "/api/agents/a-1":
			body := map[string]any{}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Fatalf("decode patch: %v", err)
			}
			patches = append(patches, body)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":             "a-1",
				"runtime_id":     "rt-1",
				"session_policy": body["session_policy"],
			})
		default:
			t.Fatalf("unexpected request %s %s", r.Method, r.URL.Path)
		}
	}))
	defer srv.Close()

	// Set one field: the stored override's other fields survive.
	setCmd := newSessionPolicyTestCmd(srv.URL, "json")
	if err := setCmd.Flags().Set("context-ceiling-tokens", "150000"); err != nil {
		t.Fatal(err)
	}
	if _, err := captureRuntimeStdout(t, func() error {
		return runAgentSessionPolicy(setCmd, []string{"a-1"})
	}); err != nil {
		t.Fatalf("set: %v", err)
	}
	// Reset: the whole override goes away and every field inherits.
	resetCmd := newSessionPolicyTestCmd(srv.URL, "json")
	if err := resetCmd.Flags().Set("reset", "true"); err != nil {
		t.Fatal(err)
	}
	if _, err := captureRuntimeStdout(t, func() error {
		return runAgentSessionPolicy(resetCmd, []string{"a-1"})
	}); err != nil {
		t.Fatalf("reset: %v", err)
	}

	if len(patches) != 2 {
		t.Fatalf("patches = %d, want 2", len(patches))
	}
	policy, ok := patches[0]["session_policy"].(map[string]any)
	if !ok {
		t.Fatalf("set body = %#v", patches[0])
	}
	if policy["policy"] != "fork_on_new_thread" {
		t.Fatalf("policy = %v, want the stored override kept", policy["policy"])
	}
	if policy["context_ceiling_tokens"] != float64(150000) {
		t.Fatalf("context_ceiling_tokens = %v, want 150000", policy["context_ceiling_tokens"])
	}
	if value, present := patches[1]["session_policy"]; !present || value != nil {
		t.Fatalf("reset body = %#v, want session_policy null", patches[1])
	}
}

func TestSessionPolicyEditsRejectResetWithSettings(t *testing.T) {
	cmd := newSessionPolicyTestCmd("http://127.0.0.1:1", "table")
	if err := cmd.Flags().Set("reset", "true"); err != nil {
		t.Fatal(err)
	}
	if err := cmd.Flags().Set("policy", "always_new"); err != nil {
		t.Fatal(err)
	}
	if _, err := collectSessionPolicyEdits(cmd); err == nil {
		t.Fatal("expected --reset with --policy to be rejected")
	}
}

func TestSessionPolicyEditsRejectUnknownUnsetField(t *testing.T) {
	cmd := newSessionPolicyTestCmd("http://127.0.0.1:1", "table")
	if err := cmd.Flags().Set("unset", "not_a_field"); err != nil {
		t.Fatal(err)
	}
	if _, err := collectSessionPolicyEdits(cmd); err == nil {
		t.Fatal("expected an unknown --unset field to be rejected")
	}
}
