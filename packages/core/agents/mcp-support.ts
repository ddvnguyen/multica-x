// The set of runtime providers whose backend carries 'agent.mcp_config' to
// the underlying CLI: directly through 'ExecOptions.McpConfig', through a
// per-task preparer in 'server/internal/daemon/execenv/' (cursor, openclaw,
// omp), or through the per-run workspace plugin (antigravity). The MCP
// config tab is hidden for every other provider so a user can't save a value
// the runtime will silently ignore. Keep this list in sync with
// 'server/pkg/agent/version.go' (SupportsTaskMCP / taskMCPUnsupportedProviders)
// and 'server/pkg/agent/managed_mcp_support.go' (whether a run gets Multica's
// own MCP servers -- Connected Apps, plugin hooks): every provider absent from
// both lists must appear in exactly one of them, and a Go test fails when the
// two drift apart.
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

/**
 * Whether a server in the runtime's own MCP configuration beats a
 * same-named Multica server. Antigravity always loads
 * ~/.gemini/config/mcp_config.json, and its entry wins the clash, so the
 * daemon fails such a run instead of letting the runtime entry stand in. For
 * every other provider the Multica server overrides the runtime one.
 */
export function providerRuntimeMcpWinsNameClash(
  provider: string | undefined | null,
): boolean {
  return provider === "antigravity";
}
