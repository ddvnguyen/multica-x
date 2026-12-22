package agent

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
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
	// Parents are ours-or-absent per checkAntigravityPluginPath above; create
	// them before the exclusive leaf Mkdir below, then re-check: a concurrent
	// replacement could have swapped a parent for a symlink in between.
	if err := os.MkdirAll(filepath.Join(cwd, ".agents", "plugins"), 0o700); err != nil {
		return "", fmt.Errorf("create antigravity MCP plugin parents: %w", err)
	}
	if err := checkAntigravityPluginPath(cwd); err != nil {
		return "", err
	}
	// Create the directory exclusively: a pre-existing multica-run dir that
	// we did not write (no exact manifest match) is refused, never adopted —
	// adopting it would let cleanup delete user files it did not create.
	// An empty leftover dir from a crashed run is safe to reuse.
	if err := os.Mkdir(pluginDir, 0o700); err != nil {
		if !os.IsExist(err) {
			return "", fmt.Errorf("create antigravity MCP plugin dir: %w", err)
		}
		dirInfo, statErr := os.Lstat(pluginDir)
		if statErr != nil {
			return "", fmt.Errorf("stat antigravity MCP plugin dir: %w", statErr)
		}
		if dirInfo.Mode()&os.ModeSymlink != 0 || !dirInfo.IsDir() {
			return "", fmt.Errorf("refusing to write: %s exists and is not a directory", pluginDir)
		}
		if entries, readErr := os.ReadDir(pluginDir); readErr != nil {
			return "", fmt.Errorf("read antigravity MCP plugin dir: %w", readErr)
		} else if len(entries) == 0 {
			// Empty leftover: safe to reuse.
		} else if !isAntigravityOwnedPlugin(pluginDir) {
			return "", fmt.Errorf("refusing to overwrite %s: not written by Multica", pluginDir)
		}
	} else {
		// Freshly created above, but Mkdir races a hostile replacement
		// between create and use: re-lstat and refuse on symlink or file.
		dirInfo, statErr := os.Lstat(pluginDir)
		if statErr != nil || dirInfo.Mode()&os.ModeSymlink != 0 || !dirInfo.IsDir() {
			return "", fmt.Errorf("refusing to write: %s is not a directory", pluginDir)
		}
	}
	config, err := json.Marshal(map[string]any{"mcpServers": servers})
	if err != nil {
		return "", fmt.Errorf("marshal antigravity MCP config: %w", err)
	}
	// Never write through a symlinked file: an attacker-planted link at any
	// of the three paths would redirect the token-bearing config out of the
	// plugin dir. Lstat first and refuse; O_EXCL creation follows.
	for _, name := range []string{"plugin.json", "mcp_config.json", ".gitignore"} {
		if st, statErr := os.Lstat(filepath.Join(pluginDir, name)); statErr == nil {
			if st.Mode()&os.ModeSymlink != 0 {
				return "", fmt.Errorf("refusing to write through symlink %s", filepath.Join(pluginDir, name))
			}
			if !st.Mode().IsRegular() {
				return "", fmt.Errorf("refusing to write: %s exists and is not a regular file", filepath.Join(pluginDir, name))
			}
		}
	}
	if err := writeAntigravityPluginFile(pluginDir, "plugin.json", []byte(antigravityMcpManifest)); err != nil {
		_ = removeAntigravityMcpPlugin(pluginDir)
		return "", err
	}
	if err := writeAntigravityPluginFile(pluginDir, "mcp_config.json", config); err != nil {
		_ = removeAntigravityMcpPlugin(pluginDir)
		return "", err
	}
	// Best-effort: keeps `git status` clean in checkouts. A failure here must
	// not strand the token-bearing config on disk unreported OR fail the run
	// over a cosmetic file — remove the whole plugin tree and report.
	if err := writeAntigravityPluginFile(pluginDir, ".gitignore", []byte("*\n")); err != nil {
		_ = removeAntigravityMcpPlugin(pluginDir)
		return "", err
	}
	return pluginDir, nil
}

// writeAntigravityPluginFile creates or truncates one plugin file with 0600
// permissions. The caller rejects symlinks and non-regular files first; the
// O_EXCL create plus rename makes the content swap atomic so a concurrent
// reader never sees a half-written token-bearing config.
func writeAntigravityPluginFile(pluginDir, name string, content []byte) error {
	tmp, err := os.CreateTemp(pluginDir, "."+name+".*")
	if err != nil {
		return fmt.Errorf("write antigravity plugin %s: %w", name, err)
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if _, err := tmp.Write(content); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write antigravity plugin %s: %w", name, err)
	}
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write antigravity plugin %s: %w", name, err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("write antigravity plugin %s: %w", name, err)
	}
	if err := os.Rename(tmpName, filepath.Join(pluginDir, name)); err != nil {
		return fmt.Errorf("write antigravity plugin %s: %w", name, err)
	}
	return nil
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

// antigravityMcpManifest is the exact plugin.json content Multica writes.
// Ownership is byte equality against it, not a substring match: a foreign
// directory that merely mentions "multica-run" must never be treated as ours.
const antigravityMcpManifest = `{"name": "multica-run", "version": "0.0.1"}`

// isAntigravityOwnedPlugin reports whether pluginDir holds the manifest we
// wrote. Symlinks, missing files and any other content mean "not ours". The
// manifest itself must be a regular file: Lstat rejects a symlinked
// plugin.json that would otherwise read as ours through the link.
func isAntigravityOwnedPlugin(pluginDir string) bool {
	info, err := os.Lstat(pluginDir)
	if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return false
	}
	manifestPath := filepath.Join(pluginDir, "plugin.json")
	st, err := os.Lstat(manifestPath)
	if err != nil || st.Mode()&os.ModeSymlink != 0 || !st.Mode().IsRegular() {
		return false
	}
	manifest, err := os.ReadFile(manifestPath)
	if err != nil {
		return false
	}
	return string(bytes.TrimSpace(manifest)) == antigravityMcpManifest
}

// antigravityPluginCwd recovers the task cwd from a plugin dir path. It
// accepts only the exact .../.agents/plugins/multica-run shape so cleanup
// can apply the same symlink gate as the write path before touching disk.
func antigravityPluginCwd(pluginDir string) (string, bool) {
	leaf := filepath.Base(pluginDir)
	if leaf != antigravityMcpPluginName {
		return "", false
	}
	plugins := filepath.Dir(pluginDir)
	if filepath.Base(plugins) != "plugins" {
		return "", false
	}
	agents := filepath.Dir(plugins)
	if filepath.Base(agents) != ".agents" {
		return "", false
	}
	return filepath.Dir(agents), true
}

// removeAntigravityMcpPlugin deletes the plugin tree we created and prunes
// parent dirs we created when left empty. It only ever touches the exact
// .../.agents/plugins/multica-run path: a missing dir, a symlink, or a
// non-dir at any level is left alone. Parent pruning stops at the first
// non-empty dir and never removes .agents or plugins dirs that contain other
// entries (e.g. a user's own plugin).
func removeAntigravityMcpPlugin(pluginDir string) error {
	// Same shape gate as the write path: only a .../.agents/plugins/multica-run
	// path is ever ours. Deriving a missing/absent tail is fine (idempotent
	// cleanup), but a symlinked or non-dir .agents/plugins must stop us
	// before RemoveAll — ReadDir/Lstat on a symlinked parent would already
	// have resolved through the link.
	cwd, ok := antigravityPluginCwd(pluginDir)
	if !ok {
		return nil
	}
	if err := checkAntigravityPluginPath(cwd); err != nil {
		return nil
	}
	if !isAntigravityOwnedPlugin(pluginDir) {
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

// Managed MCP delivery for Antigravity (MUL-11306).
//
// agy has no --mcp-config flag. In print mode it reads mcp_config.json from
// ~/.gemini/config, from .agents/ at the root of its working directory, and
// from .agents/ in every --add-dir directory. The managed set is written to a
// run-scoped temp directory passed with --add-dir, so it never touches the
// task's working directory or a user's repository, and it is removed when the
// process exits.
//
// agy loads the other two files on every run and they win a same-name clash:
// their entry starts, with its own command and credentials, and the managed
// one is skipped without a word. A run whose managed set clashes with either
// file therefore fails before agy starts.

const (
	antigravityMcpDirPrefix = "multica-agy-mcp-"
	// antigravityMcpMinVersion is the oldest agy verified to load an --add-dir
	// directory's .agents/mcp_config.json in print mode. It is a capability
	// floor: older agy keeps running agents that have no MCP configuration.
	antigravityMcpMinVersion = "1.5.31"
)

// antigravitySupportsManagedMcp reports whether the agy behind cfg loads a
// managed MCP set. Custom runtime profiles only promise agy's command line,
// not its version scheme, so they are not held to the floor, as with Pi.
func antigravitySupportsManagedMcp(cfg Config) bool {
	return !cfg.BuiltinRuntime || antigravityMcpVersionError(cfg.CLIVersion) == nil
}

// antigravityMcpVersionError says "requires a newer version" so the task
// failure classifier files it as an outdated runtime, like Pi's floor.
func antigravityMcpVersionError(version string) error {
	detected, err := parseSemver(version)
	if err != nil {
		return fmt.Errorf("antigravity MCP requires a newer version: agy %s or later; could not verify detected version %q; upgrade agy or remove the MCP configuration", antigravityMcpMinVersion, version)
	}
	minimum, _ := parseSemver(antigravityMcpMinVersion)
	if detected.lessThan(minimum) {
		return fmt.Errorf("antigravity MCP requires a newer version: agy %s or later (detected %s); upgrade agy or remove the MCP configuration", antigravityMcpMinVersion, version)
	}
	return nil
}

// prepareAntigravityMcp writes the managed set for one run. It returns the
// directory to pass with --add-dir ("" when there is nothing to load) and a
// note for the prompt naming servers agy cannot load, since the brief may
// still point the agent at their tools.
func (b *antigravityBackend) prepareAntigravityMcp(opts ExecOptions) (dir, notice string, err error) {
	if !hasManagedMcpConfig(opts.McpConfig) {
		return "", "", nil
	}
	servers, dropped, err := antigravityMcpServers(opts.McpConfig)
	if err != nil {
		return "", "", err
	}
	if len(dropped) > 0 {
		notice = mcpServersUnavailableNotice(dropped)
		b.cfg.Logger.Warn("agy cannot load these MCP servers; left out of this run", "servers", dropped)
	}
	if len(servers) == 0 {
		return "", notice, nil
	}
	if b.cfg.BuiltinRuntime {
		if err := antigravityMcpVersionError(b.cfg.CLIVersion); err != nil {
			return "", "", err
		}
	}
	if err := antigravityMcpNameClash(servers, antigravityGlobalMcpConfigPath(), opts.Cwd); err != nil {
		return "", "", err
	}
	dir, err = writeAntigravityMcpDir(servers)
	return dir, notice, err
}

// antigravityMcpServers translates the managed set into what agy reads:
// command/args/env for stdio and url/headers for Streamable HTTP. agy ignores
// `type`, starts a server marked `disabled: true` (it only hides the tools) and
// ignores `enabled: false`, so disabled entries are left out here. An SSE
// entry, which agy would dial as Streamable HTTP, and an entry with neither a
// command nor a URL are returned in dropped.
func antigravityMcpServers(raw json.RawMessage) (map[string]any, []string, error) {
	var doc struct {
		McpServers map[string]json.RawMessage `json:"mcpServers"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, nil, fmt.Errorf("parse mcp_config: %w", err)
	}
	servers := make(map[string]any, len(doc.McpServers))
	var dropped []string
	for name, rawEntry := range doc.McpServers {
		var entry map[string]any
		if json.Unmarshal(rawEntry, &entry) != nil || entry == nil {
			dropped = append(dropped, name)
			continue
		}
		if enabled, ok := entry["enabled"].(bool); ok && !enabled {
			continue
		}
		if disabled, ok := entry["disabled"].(bool); ok && disabled {
			continue
		}
		server, ok := antigravityMcpServer(entry)
		if !ok {
			dropped = append(dropped, name)
			continue
		}
		servers[name] = server
	}
	sort.Strings(dropped)
	return servers, dropped, nil
}

func antigravityMcpServer(entry map[string]any) (map[string]any, bool) {
	if _, ok := entry["command"]; ok {
		command, err := openCodeCommand(entry)
		if err != nil || len(command) == 0 || strings.TrimSpace(command[0]) == "" {
			return nil, false
		}
		server := map[string]any{"command": command[0]}
		if len(command) > 1 {
			server["args"] = command[1:]
		}
		if env, ok := entry["env"].(map[string]any); ok {
			server["env"] = env
		}
		return server, true
	}
	url, _ := entry["url"].(string)
	kind, _ := entry["type"].(string)
	if strings.TrimSpace(url) == "" || strings.EqualFold(strings.TrimSpace(kind), "sse") {
		return nil, false
	}
	server := map[string]any{"url": url}
	if headers, ok := entry["headers"].(map[string]any); ok {
		server["headers"] = headers
	}
	return server, true
}

func antigravityGlobalMcpConfigPath() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".gemini", "config", "mcp_config.json")
}

// antigravityMcpNameClash fails when a managed server shares its name with an
// entry in the global config or in the working directory's own
// .agents/mcp_config.json, the two files agy prefers over --add-dir ones.
func antigravityMcpNameClash(servers map[string]any, globalPath, cwd string) error {
	files := []string{globalPath}
	if cwd != "" {
		files = append(files, filepath.Join(cwd, ".agents", "mcp_config.json"))
	}
	for _, file := range files {
		if file == "" {
			continue
		}
		existing := readAntigravityMcpNames(file)
		var clash []string
		for name := range servers {
			if existing[name] {
				clash = append(clash, "`"+name+"`")
			}
		}
		if len(clash) > 0 {
			sort.Strings(clash)
			return fmt.Errorf("antigravity MCP server %s is also defined in %s, and agy would start that entry instead of the one Multica manages; rename the server in Multica or remove it from that file", strings.Join(clash, ", "), file)
		}
	}
	return nil
}

// readAntigravityMcpNames returns the server names in one mcp_config.json. agy
// parses the file as strict JSON and treats an empty file as no servers. A
// file that is missing or that agy could not parse either names nothing here;
// in the second case agy reports the error itself.
func readAntigravityMcpNames(path string) map[string]bool {
	raw, err := os.ReadFile(path)
	if err != nil || len(bytes.TrimSpace(raw)) == 0 {
		return nil
	}
	var doc struct {
		McpServers map[string]json.RawMessage `json:"mcpServers"`
	}
	if json.Unmarshal(raw, &doc) != nil {
		return nil
	}
	names := make(map[string]bool, len(doc.McpServers))
	for name := range doc.McpServers {
		names[name] = true
	}
	return names
}

// writeAntigravityMcpDir writes <temp>/multica-agy-mcp-*/.agents/mcp_config.json.
// The file holds credentials in the clear (agy does not expand ${VAR}), so the
// directory is private to the daemon user and removeAntigravityMcpDir deletes
// it when the run ends.
func writeAntigravityMcpDir(servers map[string]any) (string, error) {
	encoded, err := json.MarshalIndent(map[string]any{"mcpServers": servers}, "", "  ")
	if err != nil {
		return "", err
	}
	dir, err := os.MkdirTemp("", antigravityMcpDirPrefix)
	if err != nil {
		return "", err
	}
	agentsDir := filepath.Join(dir, ".agents")
	if err := os.Mkdir(agentsDir, 0o700); err != nil {
		removeAntigravityMcpDir(dir)
		return "", err
	}
	if err := os.WriteFile(filepath.Join(agentsDir, "mcp_config.json"), encoded, 0o600); err != nil {
		removeAntigravityMcpDir(dir)
		return "", err
	}
	return dir, nil
}

// removeAntigravityMcpDir deletes a directory writeAntigravityMcpDir created
// and refuses any other path.
func removeAntigravityMcpDir(dir string) {
	if dir == "" || !strings.HasPrefix(filepath.Base(dir), antigravityMcpDirPrefix) {
		return
	}
	_ = os.RemoveAll(dir)
}

// CleanupStaleAntigravityMcpDirs removes run directories a crashed or killed
// daemon left behind. The daemon calls it once at startup, before any run.
func CleanupStaleAntigravityMcpDirs() int {
	matches, err := filepath.Glob(filepath.Join(os.TempDir(), antigravityMcpDirPrefix+"*"))
	if err != nil {
		return 0
	}
	removed := 0
	for _, dir := range matches {
		if info, err := os.Stat(dir); err != nil || !info.IsDir() {
			continue
		}
		if err := os.RemoveAll(dir); err == nil {
			removed++
		}
	}
	return removed
}

// antigravityMcpStillConnectingRe matches the line agy logs every 30s while
// print mode waits for MCP servers to connect before the turn starts, e.g.
// `MCP: 1 server(s) still connecting after 30s: probe`. The wait lasts up to
// five minutes; agy 1.5.32 emits only its init event during it.
var antigravityMcpStillConnectingRe = regexp.MustCompile(`MCP: \d+ server\(s\) still connecting after (\S+): ([^\r\n]+)`)

// antigravityMcpStillConnecting names the servers agy last reported as still
// connecting, or returns "" when the log has no such line.
func antigravityMcpStillConnecting(logPath string) string {
	if logPath == "" {
		return ""
	}
	data, err := os.ReadFile(logPath)
	if err != nil {
		return ""
	}
	matches := antigravityMcpStillConnectingRe.FindAllSubmatch(data, -1)
	if len(matches) == 0 {
		return ""
	}
	last := matches[len(matches)-1]
	return fmt.Sprintf("agy was still waiting for MCP server(s) to connect after %s: %s", last[1], strings.TrimSpace(string(last[2])))
}
