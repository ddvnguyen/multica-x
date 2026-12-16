package execenv

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Tests in this file must not run in parallel: they mutate the rollback
// environment variable.

func TestCodexMultiAgentEnabledDefaultAndOverrides(t *testing.T) {
	for _, tc := range []struct {
		name  string
		value string
		unset bool
		want  bool
	}{
		{name: "unset", unset: true, want: true},
		{name: "empty", value: "", want: true},
		{name: "1", value: "1", want: true},
		{name: "true", value: "true", want: true},
		{name: "yes", value: "yes", want: true},
		{name: "on", value: "on", want: true},
		{name: "anything else", value: "anything else", want: true},
		{name: "0", value: "0", want: false},
		{name: "false", value: "false", want: false},
		{name: "no", value: "no", want: false},
		{name: "off", value: "off", want: false},
		{name: "uppercase false", value: "FALSE", want: false},
		{name: "mixed case off", value: "Off", want: false},
		{name: "padded no", value: "  no\t", want: false},
		{name: "padded zero", value: "\n0  ", want: false},
		{name: "padded true", value: "  TRUE ", want: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.unset {
				unsetMultiAgentEnvForTest(t)
			} else {
				t.Setenv(MulticaCodexMultiAgentEnv, tc.value)
			}
			if got := codexMultiAgentEnabled(); got != tc.want {
				t.Errorf("codexMultiAgentEnabled() = %t for %q (unset=%t), want %t",
					got, tc.value, tc.unset, tc.want)
			}
		})
	}
}

func TestRenderMulticaMultiAgentBlockEnabledState(t *testing.T) {
	for _, tc := range []struct {
		name            string
		inFeaturesTable bool
		disableV2       bool
		enabled         bool
		want            string
	}{
		{
			name:    "root enabled",
			enabled: true,
			want:    multicaMultiAgentBeginMarker + "\nfeatures.multi_agent = true\n" + multicaMultiAgentEndMarker + "\n",
		},
		{
			name: "root disabled",
			want: multicaMultiAgentBeginMarker + "\nfeatures.multi_agent = false\n" + multicaMultiAgentEndMarker + "\n",
		},
		{
			name:            "in features table enabled",
			inFeaturesTable: true,
			enabled:         true,
			want:            multicaMultiAgentBeginMarker + "\nmulti_agent = true\n" + multicaMultiAgentEndMarker + "\n",
		},
		{
			name:            "in features table disabled",
			inFeaturesTable: true,
			want:            multicaMultiAgentBeginMarker + "\nmulti_agent = false\n" + multicaMultiAgentEndMarker + "\n",
		},
		{
			name:      "root enabled with V2 disabled",
			disableV2: true,
			enabled:   true,
			want: multicaMultiAgentBeginMarker + "\nfeatures.multi_agent = true\n" +
				"features.multi_agent_v2.enabled = false\n" + multicaMultiAgentEndMarker + "\n",
		},
		{
			name:            "in features table disabled with V2 disabled",
			inFeaturesTable: true,
			disableV2:       true,
			want: multicaMultiAgentBeginMarker + "\nmulti_agent = false\n" +
				"multi_agent_v2.enabled = false\n" + multicaMultiAgentEndMarker + "\n",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := renderMulticaMultiAgentBlock(tc.inFeaturesTable, tc.disableV2, tc.enabled)
			if got != tc.want {
				t.Errorf("renderMulticaMultiAgentBlock(%t, %t, %t) mismatch\n--- got ---\n%s\n--- want ---\n%s",
					tc.inFeaturesTable, tc.disableV2, tc.enabled, got, tc.want)
			}
			if !strings.Contains(got, multicaMultiAgentBeginMarker) || !strings.Contains(got, multicaMultiAgentEndMarker) {
				t.Errorf("missing managed markers in %q", got)
			}
		})
	}
}

func TestRenderMulticaAgentsBlockEnabledState(t *testing.T) {
	for _, tc := range []struct {
		name          string
		inAgentsTable bool
		enabled       bool
		want          string
	}{
		{
			name:    "root enabled",
			enabled: true,
			want:    multicaAgentsBeginMarker + "\nagents.enabled = true\n" + multicaAgentsEndMarker + "\n",
		},
		{
			name: "root disabled",
			want: multicaAgentsBeginMarker + "\nagents.enabled = false\n" + multicaAgentsEndMarker + "\n",
		},
		{
			name:          "in agents table enabled",
			inAgentsTable: true,
			enabled:       true,
			want:          multicaAgentsBeginMarker + "\nenabled = true\n" + multicaAgentsEndMarker + "\n",
		},
		{
			name:          "in agents table disabled",
			inAgentsTable: true,
			want:          multicaAgentsBeginMarker + "\nenabled = false\n" + multicaAgentsEndMarker + "\n",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := renderMulticaAgentsBlock(tc.inAgentsTable, tc.enabled)
			if got != tc.want {
				t.Errorf("renderMulticaAgentsBlock(%t, %t) mismatch\n--- got ---\n%s\n--- want ---\n%s",
					tc.inAgentsTable, tc.enabled, got, tc.want)
			}
		})
	}
}

func TestEnsureCodexMultiAgentConfigRollbackWritesFalse(t *testing.T) {
	t.Setenv(MulticaCodexMultiAgentEnv, "0")

	for name, original := range map[string]string{
		"root": `model = "o3"
features.multi_agent = true
features.multi_agent_v2 = true
agents.enabled = true
`,
		"tables": `[features]
multi_agent = true
experimental_thinking = true

[agents]
enabled = true
max_threads = 4
`,
	} {
		t.Run(name, func(t *testing.T) {
			configPath := filepath.Join(t.TempDir(), "config.toml")
			if err := os.WriteFile(configPath, []byte(original), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := ensureCodexMultiAgentConfig(configPath, "0.145.0", nil); err != nil {
				t.Fatalf("ensureCodexMultiAgentConfig failed: %v", err)
			}
			data, err := os.ReadFile(configPath)
			if err != nil {
				t.Fatal(err)
			}
			got := string(data)
			for _, marker := range []string{
				multicaMultiAgentBeginMarker, multicaMultiAgentEndMarker,
				multicaAgentsBeginMarker, multicaAgentsEndMarker,
			} {
				if !strings.Contains(got, marker) {
					t.Errorf("expected %q in rollback config, got:\n%s", marker, got)
				}
			}
			parsed := parseTOML(t, got)
			features := parsed["features"].(map[string]any)
			if features["multi_agent"] != false {
				t.Errorf("expected rollback to write features.multi_agent = false, got %#v", features["multi_agent"])
			}
			v2 := features["multi_agent_v2"].(map[string]any)
			if v2["enabled"] != false {
				t.Errorf("expected V2 to stay disabled, got %#v", v2)
			}
			agents := parsed["agents"].(map[string]any)
			if agents["enabled"] != false {
				t.Errorf("expected rollback to write agents.enabled = false, got %#v", agents["enabled"])
			}
			if strings.Contains(got, "multi_agent = true") || strings.Contains(got, "agents.enabled = true") {
				t.Errorf("user directives should be stripped under rollback, got:\n%s", got)
			}

			if err := ensureCodexMultiAgentConfig(configPath, "0.145.0", nil); err != nil {
				t.Fatalf("ensureCodexMultiAgentConfig (rerun) failed: %v", err)
			}
			repeated, err := os.ReadFile(configPath)
			if err != nil {
				t.Fatal(err)
			}
			if string(repeated) != got {
				t.Errorf("rollback config was not idempotent\n--- first ---\n%s\n--- second ---\n%s", got, repeated)
			}
		})
	}
}
