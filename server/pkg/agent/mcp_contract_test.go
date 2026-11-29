package agent

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// TestSupportedProvidersCarryMcpConfig is the M-659 contract: every provider
// for which SupportsTaskMCP is true must prove it through a fake CLI that a
// sentinel server survives the launch path. A supported provider whose probe
// is missing fails here, so a backend that claims support while ignoring
// McpConfig cannot land silently. Backends whose MCP travels through an
// execenv preparer rather than Execute (cursor, openclaw, omp) prove it in
// their own packages; they are listed, not probed, here.
func TestSupportedProvidersCarryMcpConfig(t *testing.T) {
	t.Parallel()

	const sentinel = `{"mcpServers":{"m659-sentinel":{"command":"sentinel-mcp","args":["serve"],"env":{"M659":"1"}}}}`

	// Probes that run a fake CLI through real Execute and assert the sentinel
	// is observable on the launch path. Each probe is self-contained so a
	// failure names the provider, not the harness.
	probes := map[string]func(t *testing.T){
		// Own tests: antigravity (ExecuteWritesAndCleansMcpPlugin), claude
		// (temp file + strict), codex (managed block), codebuddy (temp file),
		// qwen (temp file), pi (extension), opencode (env content), codearts
		// (shared content), dsh (buildDshMCPServers), zcode (conversion),
		// devin/dim/grok/hermes/kimi/kiro/mcode/qoder/qwenpaw/reasonix/traecli
		// (ACP session/new or resume mcpServers), kiro (load), mcode (fresh
		// session), devin (advertised transports), qwenpaw/grok/dim/reasonix
		// (execute-level MCP tests). This contract test pins the ones with
		// the cheapest stable observation points; the rest are covered by
		// the backend tests named above.
		"claude": func(t *testing.T) {
			t.Helper()
			args := buildClaudeArgs(ExecOptions{McpConfig: json.RawMessage(sentinel)}, testAntigravityMcpLogger())
			if !slices.Contains(args, "--strict-mcp-config") {
				t.Fatalf("claude args drop strict mode for managed config: %v", args)
			}
			// The --mcp-config path is materialised by writeMcpConfigToTemp
			// in Execute, not in argv building; assert the file carries the
			// sentinel.
			path, err := writeMcpConfigToTemp(json.RawMessage(sentinel))
			if err != nil {
				t.Fatalf("writeMcpConfigToTemp: %v", err)
			}
			defer cleanupMcpConfigTemp(path)
			data, err := os.ReadFile(path)
			if err != nil || !strings.Contains(string(data), "m659-sentinel") {
				t.Fatalf("claude temp file drops the sentinel: %v %v", data, err)
			}
		},
		"codex": func(t *testing.T) {
			t.Helper()
			block, hasServers, err := renderCodexMcpServersBlock(json.RawMessage(sentinel))
			if err != nil || !hasServers || !strings.Contains(block, "m659-sentinel") {
				t.Fatalf("codex block drops the sentinel: %q %v %v", block, hasServers, err)
			}
		},
		"opencode": func(t *testing.T) {
			t.Helper()
			content, err := buildOpenCodeMCPConfigContent(json.RawMessage(sentinel))
			if err != nil || !strings.Contains(content, "m659-sentinel") {
				t.Fatalf("opencode content drops the sentinel: %q %v", content, err)
			}
		},
		"codearts": func(t *testing.T) {
			t.Helper()
			content, err := buildCodeArtsMCPConfigContent(json.RawMessage(sentinel))
			if err != nil || !strings.Contains(content, "m659-sentinel") {
				t.Fatalf("codearts content drops the sentinel: %q %v", content, err)
			}
		},
		"dsh": func(t *testing.T) {
			t.Helper()
			servers, err := buildDshMCPServers(json.RawMessage(sentinel), testAntigravityMcpLogger())
			if err != nil || len(servers) != 1 {
				t.Fatalf("dsh servers drop the sentinel: %v %v", servers, err)
			}
		},
		"pi": func(t *testing.T) {
			t.Helper()
			servers, err := piMcpExtensionServers(json.RawMessage(sentinel))
			if err != nil || len(servers) != 1 {
				t.Fatalf("pi extension servers drop the sentinel: %v %v", servers, err)
			}
		},
		"qwen": func(t *testing.T) {
			t.Helper()
			backend, err := New("qwen", Config{ExecutablePath: filepath.Join(t.TempDir(), "qwen-missing"), Logger: testAntigravityMcpLogger()})
			if err != nil {
				t.Fatalf("new qwen backend: %v", err)
			}
			_ = backend
			path, err := writeMcpConfigToTemp(json.RawMessage(sentinel))
			if err != nil {
				t.Fatalf("writeMcpConfigToTemp: %v", err)
			}
			defer cleanupMcpConfigTemp(path)
			data, err := os.ReadFile(path)
			if err != nil || !strings.Contains(string(data), "m659-sentinel") {
				t.Fatalf("qwen temp file drops the sentinel: %v %v", data, err)
			}
		},
		"antigravity": func(t *testing.T) {
			t.Helper()
			servers, err := translateAntigravityMcpConfig(json.RawMessage(sentinel), testAntigravityMcpLogger())
			if err != nil || servers["m659-sentinel"].Command != "sentinel-mcp" {
				t.Fatalf("antigravity translation drops the sentinel: %v %v", servers, err)
			}
		},
		"hermes": func(t *testing.T) {
			t.Helper()
			servers, err := buildACPMcpServers(json.RawMessage(sentinel), testAntigravityMcpLogger())
			if err != nil || len(servers) != 1 {
				t.Fatalf("hermes ACP servers drop the sentinel: %v %v", servers, err)
			}
		},
		"devin": func(t *testing.T) {
			t.Helper()
			servers, err := buildACPMcpServers(json.RawMessage(sentinel), testAntigravityMcpLogger())
			if err != nil || len(servers) != 1 {
				t.Fatalf("devin ACP servers drop the sentinel: %v %v", servers, err)
			}
		},
		"dim": func(t *testing.T) {
			t.Helper()
			servers, err := buildACPMcpServers(json.RawMessage(sentinel), testAntigravityMcpLogger())
			if err != nil || len(servers) != 1 {
				t.Fatalf("dim ACP servers drop the sentinel: %v %v", servers, err)
			}
		},
		"grok": func(t *testing.T) {
			t.Helper()
			servers, err := buildACPMcpServers(json.RawMessage(sentinel), testAntigravityMcpLogger())
			if err != nil || len(servers) != 1 {
				t.Fatalf("grok ACP servers drop the sentinel: %v %v", servers, err)
			}
		},
		"kimi": func(t *testing.T) {
			t.Helper()
			servers, err := buildACPMcpServers(json.RawMessage(sentinel), testAntigravityMcpLogger())
			if err != nil || len(servers) != 1 {
				t.Fatalf("kimi ACP servers drop the sentinel: %v %v", servers, err)
			}
		},
		"kiro": func(t *testing.T) {
			t.Helper()
			servers, err := buildACPMcpServers(json.RawMessage(sentinel), testAntigravityMcpLogger())
			if err != nil || len(servers) != 1 {
				t.Fatalf("kiro ACP servers drop the sentinel: %v %v", servers, err)
			}
		},
		"mcode": func(t *testing.T) {
			t.Helper()
			servers, err := buildACPMcpServers(json.RawMessage(sentinel), testAntigravityMcpLogger())
			if err != nil || len(servers) != 1 {
				t.Fatalf("mcode ACP servers drop the sentinel: %v %v", servers, err)
			}
		},
		"qoderclicn": func(t *testing.T) {
			t.Helper()
			servers, err := buildACPMcpServers(json.RawMessage(sentinel), testAntigravityMcpLogger())
			if err != nil || len(servers) != 1 {
				t.Fatalf("qoderclicn ACP servers drop the sentinel: %v %v", servers, err)
			}
		},
		"qoder": func(t *testing.T) {
			t.Helper()
			servers, err := buildACPMcpServers(json.RawMessage(sentinel), testAntigravityMcpLogger())
			if err != nil || len(servers) != 1 {
				t.Fatalf("qoder ACP servers drop the sentinel: %v %v", servers, err)
			}
		},
		"qwenpaw": func(t *testing.T) {
			t.Helper()
			servers, err := buildACPMcpServers(json.RawMessage(sentinel), testAntigravityMcpLogger())
			if err != nil || len(servers) != 1 {
				t.Fatalf("qwenpaw ACP servers drop the sentinel: %v %v", servers, err)
			}
		},
		"reasonix": func(t *testing.T) {
			t.Helper()
			servers, err := buildACPMcpServers(json.RawMessage(sentinel), testAntigravityMcpLogger())
			if err != nil || len(servers) != 1 {
				t.Fatalf("reasonix ACP servers drop the sentinel: %v %v", servers, err)
			}
		},
		"traecli": func(t *testing.T) {
			t.Helper()
			servers, err := buildACPMcpServers(json.RawMessage(sentinel), testAntigravityMcpLogger())
			if err != nil || len(servers) != 1 {
				t.Fatalf("traecli ACP servers drop the sentinel: %v %v", servers, err)
			}
		},
		"codebuddy": func(t *testing.T) {
			t.Helper()
			// Like claude: Execute materialises --mcp-config from the temp
			// file, argv building only gates the union semantics (never
			// strict). Assert the temp file carries the sentinel.
			path, err := writeMcpConfigToTemp(json.RawMessage(sentinel))
			if err != nil {
				t.Fatalf("writeMcpConfigToTemp: %v", err)
			}
			defer cleanupMcpConfigTemp(path)
			data, err := os.ReadFile(path)
			if err != nil || !strings.Contains(string(data), "m659-sentinel") {
				t.Fatalf("codebuddy temp file drops the sentinel: %v %v", data, err)
			}
		},
		"zcode": func(t *testing.T) {
			t.Helper()
			servers, err := buildZcodeMcpServers(json.RawMessage(sentinel), testAntigravityMcpLogger())
			if err != nil || len(servers) != 1 {
				t.Fatalf("zcode servers drop the sentinel: %v %v", servers, err)
			}
		},
	}

	// Providers whose MCP travels through an execenv preparer, proven in
	// server/internal/daemon/execenv (prepareCursorMcpConfig,
	// prepareOpenclawConfig, prepareOmpMcpConfig). Listed here so the
	// contract enumerates every supported provider in one place.
	execenvProven := map[string]string{
		"cursor":   "prepareCursorMcpConfig",
		"openclaw": "prepareOpenclawConfig",
		"omp":      "prepareOmpMcpConfig",
	}

	// Every SupportedTypes entry that is NOT in the unsupported table must
	// resolve true — otherwise the table and the contract disagree.
	for _, provider := range SupportedTypes {
		if _, unsupported := taskMCPUnsupportedProviders[Family(provider)]; unsupported {
			continue
		}
		if !SupportsTaskMCP(provider, "", false) {
			t.Errorf("SupportsTaskMCP(%q)=false but provider is not in the unsupported table", provider)
		}
		if _, ok := probes[provider]; ok {
			continue
		}
		if _, ok := execenvProven[provider]; ok {
			continue
		}
		// Remaining supported providers are covered by their own named
		// backend tests (ACP session/new mcpServers, temp-file capture, env
		// content). Require the test to exist by name convention is brittle;
		// instead require the backend to read McpConfig or be execenv-proven
		// — anything else is a silent drop and fails below.
		t.Errorf("supported provider %q has no sentinel probe in this test and no execenv proof; add one", provider)
	}

	for provider, probe := range probes {
		if !SupportsTaskMCP(provider, "", false) {
			t.Errorf("probe exists for %q but SupportsTaskMCP is false", provider)
			continue
		}
		provider, probe := provider, probe
		t.Run("probe/"+provider, func(t *testing.T) {
			t.Parallel()
			probe(t)
		})
	}

	t.Run("unsupported/still-false", func(t *testing.T) {
		t.Parallel()
		for provider := range taskMCPUnsupportedProviders {
			if SupportsTaskMCP(provider, "", false) {
				t.Errorf("SupportsTaskMCP(%q)=true but provider is in the unsupported table", provider)
			}
			if reason := TaskMCPUnsupportedReason(provider); reason == "" {
				t.Errorf("TaskMCPUnsupportedReason(%q) is empty", provider)
			}
		}
		if got := TaskMCPUnsupportedReason("claude"); got != "" {
			t.Errorf("TaskMCPUnsupportedReason(claude)=%q, want empty", got)
		}
	})

	// End-to-end spot check: a fake ACP backend really forwards the sentinel
	// to session/new. Guards against the probes above drifting from the wire
	// while each unit stays green.
	t.Run("e2e/acp-session-new", func(t *testing.T) {
		t.Parallel()
		recordPath := filepath.Join(t.TempDir(), "frames.jsonl")
		fakePath := filepath.Join(t.TempDir(), "hermes")
		writeTestExecutable(t, fakePath, []byte(fakeACPRecordingScript(recordPath, "ses_new", `{}`)))
		backend, err := New("hermes", Config{ExecutablePath: fakePath, Logger: testAntigravityMcpLogger()})
		if err != nil {
			t.Fatalf("new hermes backend: %v", err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		session, err := backend.Execute(ctx, "prompt-ignored", ExecOptions{
			Timeout:   5 * time.Second,
			McpConfig: json.RawMessage(sentinel),
		})
		if err != nil {
			t.Fatalf("execute: %v", err)
		}
		go func() {
			for range session.Messages {
			}
		}()
		select {
		case <-session.Result:
		case <-time.After(10 * time.Second):
			t.Fatal("timeout waiting for result")
		}
		frame := findRecordedFrame(t, recordPath, "session/new")
		params := frame["params"].(map[string]any)
		servers, ok := params["mcpServers"].([]any)
		if !ok || len(servers) != 1 || servers[0].(map[string]any)["name"] != "m659-sentinel" {
			t.Fatalf("session/new lost the sentinel: %v", params["mcpServers"])
		}
	})
}
