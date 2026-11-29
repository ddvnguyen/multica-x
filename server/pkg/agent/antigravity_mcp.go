package agent

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// antigravityMcpPluginName is the workspace plugin directory agy discovers at
// {cwd}/.agents/plugins/<name>/ (verified with agy 1.5.20 print mode: the
// plugin's servers surface as multica-run_<server> and tool names are
// unchanged). Scoped to one daemon run: written before spawn, removed after
// the process tree exits.
const antigravityMcpPluginName = "multica-run"

// antigravityMcpEntry is one translated mcpServers entry in the workspace
// plugin's mcp_config.json. agy reads command/args/env and url/headers; type
// is dropped, sse is unsupported.
type antigravityMcpEntry struct {
	Command string            `json:"command,omitempty"`
	Args    []string          `json:"args,omitempty"`
	Env     map[string]string `json:"env,omitempty"`
	URL     string            `json:"url,omitempty"`
	Headers map[string]string `json:"headers,omitempty"`
}

// translateAntigravityMcpConfig converts a Claude-style mcp_config payload
// into the workspace-plugin mcp_config.json shape. stdio entries (command)
// pass through with env; http entries (url) pass through with headers. The
// `type` discriminator is dropped — agy classifies on command vs url. Entries
// with neither command nor url (sse, unknown) are skipped with a warning, so
// one bad entry can't kill the run's tools. Malformed top-level JSON fails
// closed so the launch never runs with a silently empty toolset.
func translateAntigravityMcpConfig(raw json.RawMessage, logger *slog.Logger) (map[string]antigravityMcpEntry, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil, nil
	}
	var parsed struct {
		McpServers map[string]json.RawMessage `json:"mcpServers"`
	}
	if err := json.Unmarshal(trimmed, &parsed); err != nil {
		return nil, fmt.Errorf("parse mcp_config json: %w", err)
	}
	if len(parsed.McpServers) == 0 {
		return nil, nil
	}
	out := make(map[string]antigravityMcpEntry, len(parsed.McpServers))
	for _, name := range sortedAntigravityMcpNames(parsed.McpServers) {
		entry, skip := convertAntigravityMcpEntry(name, parsed.McpServers[name])
		if skip != "" {
			if logger != nil {
				logger.Warn("skipping mcp_config entry agy cannot carry", "name", name, "reason", skip)
			}
			continue
		}
		out[name] = entry
	}
	if len(out) == 0 {
		return nil, nil
	}
	return out, nil
}

func sortedAntigravityMcpNames(m map[string]json.RawMessage) []string {
	names := make([]string, 0, len(m))
	for name := range m {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// convertAntigravityMcpEntry translates one entry. The second return is "" on
// success or the skip reason.
func convertAntigravityMcpEntry(name string, raw json.RawMessage) (antigravityMcpEntry, string) {
	var entry struct {
		Type    string            `json:"type"`
		Command string            `json:"command"`
		Args    []string          `json:"args"`
		Env     map[string]string `json:"env"`
		URL     string            `json:"url"`
		Headers map[string]string `json:"headers"`
	}
	if err := json.Unmarshal(raw, &entry); err != nil {
		return antigravityMcpEntry{}, fmt.Sprintf("unparseable entry: %v", err)
	}
	if t := strings.ToLower(strings.TrimSpace(entry.Type)); t == "sse" {
		return antigravityMcpEntry{}, "sse transport is not supported by the agy workspace plugin"
	}
	if command := strings.TrimSpace(entry.Command); command != "" {
		args := entry.Args
		if args == nil {
			args = []string{}
		}
		return antigravityMcpEntry{Command: command, Args: args, Env: entry.Env}, ""
	}
	if url := strings.TrimSpace(entry.URL); url != "" {
		return antigravityMcpEntry{URL: url, Headers: entry.Headers}, ""
	}
	return antigravityMcpEntry{}, "entry has neither command nor url"
}

// writeAntigravityMcpPlugin materialises the run's MCP servers as a workspace
// plugin under {cwd}/.agents/plugins/multica-run/: plugin.json,
// mcp_config.json (0600) and a .gitignore containing `*` so a workdir that is
// a git checkout never stages the token-bearing config. Parent dirs are
// created 0700 for the same reason.
//
// Safety: never follows symlinks — every path component from cwd down must be
// a real directory or absent. Returns ("", nil) when raw carries no usable
// servers, so callers can skip cleanup. A write failure returns an error and
// the caller runs without tools.
func writeAntigravityMcpPlugin(cwd string, raw json.RawMessage, logger *slog.Logger) (string, error) {
	servers, err := translateAntigravityMcpConfig(raw, logger)
	if err != nil {
		return "", err
	}
	if len(servers) == 0 {
		return "", nil
	}
	if cwd == "" {
		return "", fmt.Errorf("antigravity MCP plugin requires a working directory")
	}
	if err := checkAntigravityPluginPath(cwd); err != nil {
		return "", err
	}
	pluginDir := filepath.Join(cwd, ".agents", "plugins", antigravityMcpPluginName)
	if err := os.MkdirAll(pluginDir, 0o700); err != nil {
		return "", fmt.Errorf("create antigravity MCP plugin dir: %w", err)
	}
	config, err := json.Marshal(map[string]any{"mcpServers": servers})
	if err != nil {
		return "", fmt.Errorf("marshal antigravity MCP config: %w", err)
	}
	if err := os.WriteFile(filepath.Join(pluginDir, "plugin.json"),
		[]byte(`{"name": "multica-run", "version": "0.0.1"}`), 0o600); err != nil {
		return "", fmt.Errorf("write antigravity plugin manifest: %w", err)
	}
	if err := os.WriteFile(filepath.Join(pluginDir, "mcp_config.json"), config, 0o600); err != nil {
		return "", fmt.Errorf("write antigravity MCP config: %w", err)
	}
	// Best-effort: keeps `git status` clean in checkouts. A failure here must
	// not strand the token-bearing config on disk unreported OR fail the run
	// over a cosmetic file — remove the whole plugin tree and report.
	if err := os.WriteFile(filepath.Join(pluginDir, ".gitignore"), []byte("*\n"), 0o600); err != nil {
		_ = removeAntigravityMcpPlugin(pluginDir)
		return "", fmt.Errorf("write antigravity plugin gitignore: %w", err)
	}
	return pluginDir, nil
}

// checkAntigravityPluginPath rejects a cwd whose .agents plugin path would
// escape it: every existing component from cwd through plugins/multica-run
// must be a real directory, never a symlink.
func checkAntigravityPluginPath(cwd string) error {
	dir := cwd
	for _, elem := range []string{".agents", "plugins", antigravityMcpPluginName} {
		dir = filepath.Join(dir, elem)
		info, err := os.Lstat(dir)
		if os.IsNotExist(err) {
			return nil // absent tail: MkdirAll below creates real dirs
		}
		if err != nil {
			return fmt.Errorf("stat %s: %w", dir, err)
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("refusing to write through symlink %s", dir)
		}
		if !info.IsDir() {
			return fmt.Errorf("refusing to write: %s exists and is not a directory", dir)
		}
	}
	return nil
}

// removeAntigravityMcpPlugin deletes the plugin tree we created and prunes
// parent dirs we created when left empty. It only ever touches the exact
// .../.agents/plugins/multica-run path: a missing dir, a symlink, or a
// non-dir at any level is left alone. Parent pruning stops at the first
// non-empty dir and never removes .agents or plugins dirs that contain other
// entries (e.g. a user's own plugin).
func removeAntigravityMcpPlugin(pluginDir string) error {
	info, err := os.Lstat(pluginDir)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return nil
	}
	// Confirm we own it: the manifest we wrote names this plugin.
	manifest, err := os.ReadFile(filepath.Join(pluginDir, "plugin.json"))
	if err != nil || !bytes.Contains(manifest, []byte(antigravityMcpPluginName)) {
		return nil
	}
	if err := os.RemoveAll(pluginDir); err != nil {
		return err
	}
	// Prune parents we may have created, innermost first, while empty.
	dir := filepath.Dir(pluginDir) // .../.agents/plugins
	for range 2 {
		entries, err := os.ReadDir(dir)
		if err != nil || len(entries) > 0 {
			break
		}
		// Never remove a symlink or a non-dir, even when empty.
		st, err := os.Lstat(dir)
		if err != nil || st.Mode()&os.ModeSymlink != 0 || !st.IsDir() {
			break
		}
		if err := os.Remove(dir); err != nil {
			break
		}
		dir = filepath.Dir(dir)
	}
	return nil
}
