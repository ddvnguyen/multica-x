package execenv

// Sentinel contract for the execenv-owned MCP path (M-673 fix 3): cursor,
// openclaw and omp carry managed MCP servers through a full Prepare, not
// through agent Execute. Each subtest runs the real Prepare with a sentinel
// server and asserts it lands in the materialised config. Removing the
// provider's preparer call from Prepare drops the sentinel and fails the
// test — the agent-side contract (TestSupportedProvidersCarryMcpConfig)
// cannot see these providers, so this file is their proof.

import (
	"encoding/json"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const mcpSentinelConfig = `{"mcpServers":{"m659-sentinel":{"command":"sentinel-mcp","args":["serve"],"env":{"M659":"1"}}}}`

func mcpSentinelLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func TestPrepareDeliversManagedMcpSentinel(t *testing.T) {
	// Deliberately serial: the openclaw subtest installs installOpenclawStub,
	// which swaps the process-global openclawExec hook. A parallel test
	// would answer other tests' `config file` calls with this test's stub
	// (observed as TestOpenclawActiveConfigPathFallsBackToConfigFile reading
	// this test's temp path). Do not add t.Parallel here or in the subtests.

	t.Run("cursor", func(t *testing.T) {
		workDir := t.TempDir()
		env, err := Prepare(PrepareParams{
			WorkspacesRoot: t.TempDir(),
			WorkspaceID:    "ws-mcp-sentinel",
			TaskID:         "cursor-mcp-sentinel",
			Provider:       "cursor",
			LocalWorkDir:   workDir,
			McpConfig:      json.RawMessage(mcpSentinelConfig),
			Task:           TaskContextForEnv{IssueID: "11111111-2222-3333-4444-555555555555"},
		}, mcpSentinelLogger())
		if err != nil {
			t.Fatalf("Prepare(cursor): %v", err)
		}
		raw, err := os.ReadFile(filepath.Join(workDir, ".cursor", "mcp.json"))
		if err != nil {
			t.Fatalf("read .cursor/mcp.json: %v", err)
		}
		if !strings.Contains(string(raw), "m659-sentinel") || !strings.Contains(string(raw), "sentinel-mcp") {
			t.Fatalf(".cursor/mcp.json drops the sentinel: %s", raw)
		}
		_ = env
	})

	t.Run("omp", func(t *testing.T) {
		workDir := t.TempDir()
		env, err := Prepare(PrepareParams{
			WorkspacesRoot: t.TempDir(),
			WorkspaceID:    "ws-mcp-sentinel",
			TaskID:         "omp-mcp-sentinel",
			Provider:       "omp",
			LocalWorkDir:   workDir,
			McpConfig:      json.RawMessage(mcpSentinelConfig),
			Task:           TaskContextForEnv{IssueID: "11111111-2222-3333-4444-555555555555"},
		}, mcpSentinelLogger())
		if err != nil {
			t.Fatalf("Prepare(omp): %v", err)
		}
		raw, err := os.ReadFile(filepath.Join(workDir, ".omp", "mcp.json"))
		if err != nil {
			t.Fatalf("read .omp/mcp.json: %v", err)
		}
		if !strings.Contains(string(raw), "m659-sentinel") || !strings.Contains(string(raw), "sentinel-mcp") {
			t.Fatalf(".omp/mcp.json drops the sentinel: %s", raw)
		}
		_ = env
	})

	t.Run("openclaw", func(t *testing.T) {
		userCfgDir := t.TempDir()
		userCfgPath := filepath.Join(userCfgDir, "openclaw.json")
		if err := os.WriteFile(userCfgPath, []byte(`{"gateway":{"port":18789}}`), 0o600); err != nil {
			t.Fatal(err)
		}
		stub := installOpenclawStub(t, map[string]openclawResponse{
			"config file":                   {stdout: userCfgPath},
			"config get agents.list --json": {stdout: "null"},
		})
		workDir := t.TempDir()
		env, err := Prepare(PrepareParams{
			WorkspacesRoot: t.TempDir(),
			WorkspaceID:    "ws-mcp-sentinel",
			TaskID:         "openclaw-mcp-sentinel",
			Provider:       "openclaw",
			OpenclawBin:    stub.bin,
			LocalWorkDir:   workDir,
			McpConfig:      json.RawMessage(mcpSentinelConfig),
			Task:           TaskContextForEnv{IssueID: "11111111-2222-3333-4444-555555555555"},
		}, mcpSentinelLogger())
		if err != nil {
			t.Fatalf("Prepare(openclaw): %v", err)
		}
		if env.OpenclawConfigPath == "" {
			t.Fatal("Prepare(openclaw) did not set OpenclawConfigPath")
		}
		raw, err := os.ReadFile(env.OpenclawConfigPath)
		if err != nil {
			t.Fatalf("read openclaw wrapper config: %v", err)
		}
		if !strings.Contains(string(raw), "m659-sentinel") || !strings.Contains(string(raw), "sentinel-mcp") {
			t.Fatalf("openclaw wrapper config drops the sentinel: %s", raw)
		}
	})
}
