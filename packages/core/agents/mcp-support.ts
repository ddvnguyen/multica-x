// The set of runtime providers whose backend carries `agent.mcp_config` to
// the underlying CLI: directly through `ExecOptions.McpConfig`, through a
// per-task preparer in `server/internal/daemon/execenv/` (cursor, openclaw,
// omp), or through the per-run workspace plugin (antigravity). The MCP
// config tab is hidden for every other provider so a user can't save a value
// the runtime will silently ignore. Keep this list in sync with
// `server/pkg/agent/version.go` (SupportsTaskMCP / taskMCPUnsupportedProviders):
// every provider absent from both lists must appear in exactly one of them.
const MCP_SUPPORTED_PROVIDERS = new Set([
  "antigravity",
  "claude",
  "codebuddy",
  "codearts",
  "codex",
  "cursor",
  "grok",
  "hermes",
  "kimi",
  "reasonix",
  "dsh",
  "kiro",
  "opencode",
  "opencode2",
  "openclaw",
  "pi",
  "qoder",
  "qoderclicn",
  "qwen",
  "qwenpaw",
  "mcode",
  "devin",
  "traecli",
  "dim",
  "omp",
  "zcode",
]);

export function providerSupportsMcpConfig(provider: string | undefined | null): boolean {
  if (!provider) return false;
  return MCP_SUPPORTED_PROVIDERS.has(provider);
}
