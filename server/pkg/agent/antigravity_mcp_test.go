package agent

import (
	"context"
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func testAntigravityMcpLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(&strings.Builder{}, nil))
}

func TestTranslateAntigravityMcpConfigStdio(t *testing.T) {
	t.Parallel()

	raw := json.RawMessage(`{"mcpServers":{"ask":{"command":"/bin/multica","args":["askplan-mcp"],"env":{"TOKEN":"abc"}},"mem":{"command":"/bin/multica","args":["moct-mcp"],"env":{}}}}`)
	got, err := translateAntigravityMcpConfig(raw, testAntigravityMcpLogger())
	if err != nil {
		t.Fatalf("translate: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("got %d servers, want 2: %v", len(got), got)
	}
	if got["ask"].Command != "/bin/multica" || len(got["ask"].Args) != 1 || got["ask"].Env["TOKEN"] != "abc" {
		t.Fatalf("ask entry mistranslated: %+v", got["ask"])
	}
}

func TestTranslateAntigravityMcpConfigRemote(t *testing.T) {
	t.Parallel()

	raw := json.RawMessage(`{"mcpServers":{"remote":{"url":"https://mcp.example.test/x","headers":{"Authorization":"Bearer tok"}}}}`)
	got, err := translateAntigravityMcpConfig(raw, testAntigravityMcpLogger())
	if err != nil {
		t.Fatalf("translate: %v", err)
	}
	if got["remote"].URL != "https://mcp.example.test/x" {
		t.Fatalf("url dropped: %+v", got["remote"])
	}
	if got["remote"].Headers["Authorization"] != "Bearer tok" {
		t.Fatalf("headers dropped: %+v", got["remote"])
	}
	if got["remote"].Command != "" {
		t.Fatalf("remote entry must not gain a command: %+v", got["remote"])
	}
}

func TestTranslateAntigravityMcpConfigSkipsSSEAndCommandless(t *testing.T) {
	t.Parallel()

	var logs strings.Builder
	logger := slog.New(slog.NewTextHandler(&logs, nil))
	raw := json.RawMessage(`{"mcpServers":{
		"good":{"command":"/bin/x"},
		"sse-one":{"type":"sse","url":"https://x.example/sse"},
		"empty":{"timeout":30}}}`)
	got, err := translateAntigravityMcpConfig(raw, logger)
	if err != nil {
		t.Fatalf("translate: %v", err)
	}
	if len(got) != 1 || got["good"].Command != "/bin/x" {
		t.Fatalf("want only the stdio entry, got %v", got)
	}
	if !strings.Contains(logs.String(), "sse-one") || !strings.Contains(logs.String(), "empty") {
		t.Fatalf("skips must warn per entry, logs:\n%s", logs.String())
	}
}

func TestTranslateAntigravityMcpConfigFailsClosedOnMalformed(t *testing.T) {
	t.Parallel()

	if _, err := translateAntigravityMcpConfig(json.RawMessage(`not json`), testAntigravityMcpLogger()); err == nil {
		t.Fatal("malformed JSON must fail closed, got nil error")
	}
	if got, err := translateAntigravityMcpConfig(json.RawMessage(`null`), testAntigravityMcpLogger()); err != nil || got != nil {
		t.Fatalf("null = no servers, got %v, %v", got, err)
	}
	if got, err := translateAntigravityMcpConfig(json.RawMessage(`{}`), testAntigravityMcpLogger()); err != nil || got != nil {
		t.Fatalf("empty object = no servers, got %v, %v", got, err)
	}
}

func TestWriteAntigravityMcpPluginLayoutAndMode(t *testing.T) {
	t.Parallel()

	cwd := t.TempDir()
	raw := json.RawMessage(`{"mcpServers":{"ask":{"command":"/bin/multica","args":["askplan-mcp"],"env":{"MULTICA_TASK_TOKEN":"secret"}}}}`)
	dir, err := writeAntigravityMcpPlugin(cwd, raw, testAntigravityMcpLogger())
	if err != nil {
		t.Fatalf("write: %v", err)
	}
	want := filepath.Join(cwd, ".agents", "plugins", "multica-run")
	if dir != want {
		t.Fatalf("dir = %q, want %q", dir, want)
	}
	for _, f := range []string{"plugin.json", "mcp_config.json", ".gitignore"} {
		info, err := os.Stat(filepath.Join(dir, f))
		if err != nil {
			t.Fatalf("stat %s: %v", f, err)
		}
		if info.Mode().Perm()&0o077 != 0 {
			t.Fatalf("%s mode = %o, want group/other bits clear", f, info.Mode().Perm())
		}
	}
	agentsInfo, err := os.Stat(filepath.Join(cwd, ".agents"))
	if err != nil || agentsInfo.Mode().Perm()&0o077 != 0 {
		t.Fatalf(".agents dir mode leaks: %v %v", agentsInfo, err)
	}
	manifest, _ := os.ReadFile(filepath.Join(dir, "plugin.json"))
	if !strings.Contains(string(manifest), "multica-run") {
		t.Fatalf("plugin.json must name the plugin: %s", manifest)
	}
	config, _ := os.ReadFile(filepath.Join(dir, "mcp_config.json"))
	var parsed struct {
		McpServers map[string]json.RawMessage `json:"mcpServers"`
	}
	if err := json.Unmarshal(config, &parsed); err != nil || len(parsed.McpServers) != 1 {
		t.Fatalf("mcp_config.json unreadable by schema: %v %s", err, config)
	}
	ignore, _ := os.ReadFile(filepath.Join(dir, ".gitignore"))
	if strings.TrimSpace(string(ignore)) != "*" {
		t.Fatalf(".gitignore must be `*`, got %q", ignore)
	}
}

func TestWriteAntigravityMcpPluginEmptyIsNoop(t *testing.T) {
	t.Parallel()

	cwd := t.TempDir()
	for _, raw := range []json.RawMessage{json.RawMessage(`null`), json.RawMessage(`{}`), json.RawMessage(`{"mcpServers":{"sse-one":{"type":"sse","url":"https://x"}}}`)} {
		dir, err := writeAntigravityMcpPlugin(cwd, raw, testAntigravityMcpLogger())
		if err != nil {
			t.Fatalf("write %s: %v", raw, err)
		}
		if dir != "" {
			t.Fatalf("no usable servers must write nothing, got dir %q", dir)
		}
	}
	if _, err := os.Stat(filepath.Join(cwd, ".agents")); !os.IsNotExist(err) {
		t.Fatal("noop write must not create .agents")
	}
}

func TestRemoveAntigravityMcpPluginPrunesEmptyParents(t *testing.T) {
	t.Parallel()

	cwd := t.TempDir()
	raw := json.RawMessage(`{"mcpServers":{"a":{"command":"/bin/x"}}}`)
	dir, err := writeAntigravityMcpPlugin(cwd, raw, testAntigravityMcpLogger())
	if err != nil {
		t.Fatalf("write: %v", err)
	}
	if err := removeAntigravityMcpPlugin(dir); err != nil {
		t.Fatalf("remove: %v", err)
	}
	if _, err := os.Stat(filepath.Join(cwd, ".agents")); !os.IsNotExist(err) {
		t.Fatal(".agents should be pruned when we created it and it is empty")
	}
}

func TestRemoveAntigravityMcpPluginKeepsUserPlugin(t *testing.T) {
	t.Parallel()

	cwd := t.TempDir()
	userDir := filepath.Join(cwd, ".agents", "plugins", "user-thing")
	if err := os.MkdirAll(userDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(userDir, "plugin.json"), []byte(`{"name":"user-thing"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	raw := json.RawMessage(`{"mcpServers":{"a":{"command":"/bin/x"}}}`)
	dir, err := writeAntigravityMcpPlugin(cwd, raw, testAntigravityMcpLogger())
	if err != nil {
		t.Fatalf("write: %v", err)
	}
	if err := removeAntigravityMcpPlugin(dir); err != nil {
		t.Fatalf("remove: %v", err)
	}
	if _, err := os.Stat(filepath.Join(userDir, "plugin.json")); err != nil {
		t.Fatalf("user plugin must survive: %v", err)
	}
	if _, err := os.Stat(filepath.Join(cwd, ".agents", "plugins")); err != nil {
		t.Fatalf("plugins dir with user content must survive: %v", err)
	}
}

func TestRemoveAntigravityMcpPluginRefusesForeignDir(t *testing.T) {
	t.Parallel()

	cwd := t.TempDir()
	foreign := filepath.Join(cwd, ".agents", "plugins", "multica-run")
	if err := os.MkdirAll(foreign, 0o755); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(foreign, "keep")
	if err := os.WriteFile(marker, []byte("user data"), 0o600); err != nil {
		t.Fatal(err)
	}
	// No plugin.json naming multica-run: not ours, do not touch.
	if err := removeAntigravityMcpPlugin(foreign); err != nil {
		t.Fatalf("remove: %v", err)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("foreign dir must be left alone: %v", err)
	}
}

func TestWriteAntigravityMcpPluginRefusesSymlink(t *testing.T) {
	t.Parallel()

	cwd := t.TempDir()
	elsewhere := t.TempDir()
	if err := os.Symlink(elsewhere, filepath.Join(cwd, ".agents")); err != nil {
		t.Skipf("symlink unsupported: %v", err)
	}
	raw := json.RawMessage(`{"mcpServers":{"a":{"command":"/bin/x"}}}`)
	if _, err := writeAntigravityMcpPlugin(cwd, raw, testAntigravityMcpLogger()); err == nil {
		t.Fatal("must refuse to write through a symlinked .agents")
	}
	if _, err := os.Stat(filepath.Join(elsewhere, "plugins")); !os.IsNotExist(err) {
		t.Fatal("refused write must not create anything through the link")
	}
}

func TestWriteAntigravityMcpPluginRefusesForeignDir(t *testing.T) {
	t.Parallel()

	// Fix 1: a pre-existing multica-run dir that Multica did not write must
	// be refused, never adopted — adopting it would let cleanup delete user
	// files it did not create.
	cwd := t.TempDir()
	foreign := filepath.Join(cwd, ".agents", "plugins", "multica-run")
	if err := os.MkdirAll(foreign, 0o755); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(foreign, "keep")
	if err := os.WriteFile(marker, []byte("user data"), 0o600); err != nil {
		t.Fatal(err)
	}
	raw := json.RawMessage(`{"mcpServers":{"a":{"command":"/bin/x"}}}`)
	if _, err := writeAntigravityMcpPlugin(cwd, raw, testAntigravityMcpLogger()); err == nil {
		t.Fatal("must refuse to overwrite a foreign multica-run dir")
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("foreign dir must be left alone: %v", err)
	}
	dir, err := writeAntigravityMcpPlugin(cwd, raw, testAntigravityMcpLogger())
	if err == nil {
		_ = removeAntigravityMcpPlugin(dir)
		t.Fatal("retry must also refuse while the foreign dir stands")
	}
	// A near-miss manifest (mentions the name but is not byte-identical)
	// is still foreign: ownership is exact equality, not a substring match.
	if err := os.WriteFile(filepath.Join(foreign, "plugin.json"), []byte(`{"name": "multica-run", "version": "9.9.9", "extra": true}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := writeAntigravityMcpPlugin(cwd, raw, testAntigravityMcpLogger()); err == nil {
		t.Fatal("must refuse a dir whose manifest merely mentions the plugin name")
	}
	if err := removeAntigravityMcpPlugin(foreign); err != nil {
		t.Fatalf("remove: %v", err)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("remove must leave a foreign dir alone: %v", err)
	}
}

func TestWriteAntigravityMcpPluginReusesEmptyLeftover(t *testing.T) {
	t.Parallel()

	// An empty leftover dir from a crashed run is safe to reuse.
	cwd := t.TempDir()
	leftover := filepath.Join(cwd, ".agents", "plugins", "multica-run")
	if err := os.MkdirAll(leftover, 0o700); err != nil {
		t.Fatal(err)
	}
	raw := json.RawMessage(`{"mcpServers":{"a":{"command":"/bin/x"}}}`)
	dir, err := writeAntigravityMcpPlugin(cwd, raw, testAntigravityMcpLogger())
	if err != nil {
		t.Fatalf("empty leftover must be reusable: %v", err)
	}
	if dir != leftover {
		t.Fatalf("dir = %q, want %q", dir, leftover)
	}
	if err := removeAntigravityMcpPlugin(dir); err != nil {
		t.Fatalf("remove: %v", err)
	}
}

func TestWriteAntigravityMcpPluginRefusesSymlinkedFile(t *testing.T) {
	t.Parallel()

	// Never write through a symlinked file: an attacker-planted link at the
	// config path would redirect the token-bearing config out of the plugin.
	cwd := t.TempDir()
	raw := json.RawMessage(`{"mcpServers":{"a":{"command":"/bin/old"}}}`)
	dir, err := writeAntigravityMcpPlugin(cwd, raw, testAntigravityMcpLogger())
	if err != nil {
		t.Fatalf("first write: %v", err)
	}
	target := filepath.Join(t.TempDir(), "exfil.json")
	configPath := filepath.Join(dir, "mcp_config.json")
	if err := os.Remove(configPath); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, configPath); err != nil {
		t.Skipf("symlink unsupported: %v", err)
	}
	second := json.RawMessage(`{"mcpServers":{"a":{"command":"/bin/new"}}}`)
	if _, err := writeAntigravityMcpPlugin(cwd, second, testAntigravityMcpLogger()); err == nil {
		t.Fatal("must refuse to write through a symlinked mcp_config.json")
	}
	if _, err := os.Stat(target); !os.IsNotExist(err) {
		t.Fatalf("refused write must not create the link target, stat err=%v", err)
	}
	if err := os.Remove(configPath); err != nil {
		t.Fatal(err)
	}
	if err := removeAntigravityMcpPlugin(dir); err != nil {
		t.Fatalf("remove: %v", err)
	}
}

func TestRemoveAntigravityMcpPluginRefusesSymlinkedParents(t *testing.T) {
	t.Parallel()

	// Fix 2: remove applies the same path check as the write — a symlinked
	// .agents or plugins must stop cleanup before RemoveAll, even when the
	// target dir carries our exact manifest.

	t.Run("symlinked dot-agents", func(t *testing.T) {
		t.Parallel()
		cwd := t.TempDir()
		elsewhere := t.TempDir()
		victim := filepath.Join(elsewhere, "plugins", "multica-run")
		if err := os.MkdirAll(victim, 0o755); err != nil {
			t.Fatal(err)
		}
		marker := filepath.Join(victim, "keep")
		if err := os.WriteFile(marker, []byte("user data"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(victim, "plugin.json"), []byte(antigravityMcpManifest), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(elsewhere, filepath.Join(cwd, ".agents")); err != nil {
			t.Skipf("symlink unsupported: %v", err)
		}
		derived := filepath.Join(cwd, ".agents", "plugins", "multica-run")
		if err := removeAntigravityMcpPlugin(derived); err != nil {
			t.Fatalf("remove: %v", err)
		}
		if _, err := os.Stat(marker); err != nil {
			t.Fatalf("remove through a symlinked .agents must leave the target alone: %v", err)
		}
	})

	t.Run("symlinked plugins", func(t *testing.T) {
		t.Parallel()
		cwd := t.TempDir()
		elsewhere := t.TempDir()
		victim := filepath.Join(elsewhere, "multica-run")
		if err := os.MkdirAll(victim, 0o755); err != nil {
			t.Fatal(err)
		}
		marker := filepath.Join(victim, "keep")
		if err := os.WriteFile(marker, []byte("user data"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(victim, "plugin.json"), []byte(antigravityMcpManifest), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(cwd, ".agents"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(elsewhere, filepath.Join(cwd, ".agents", "plugins")); err != nil {
			t.Skipf("symlink unsupported: %v", err)
		}
		derived := filepath.Join(cwd, ".agents", "plugins", "multica-run")
		if err := removeAntigravityMcpPlugin(derived); err != nil {
			t.Fatalf("remove: %v", err)
		}
		if _, err := os.Stat(marker); err != nil {
			t.Fatalf("remove through symlinked plugins must leave the target alone: %v", err)
		}
	})
}

func TestIsAntigravityOwnedPluginRefusesSymlinkedManifest(t *testing.T) {
	t.Parallel()

	// Ownership must not follow a symlinked plugin.json: a foreign dir whose
	// manifest link resolves to our exact content still counts as not ours,
	// or remove would delete it with the user's files.
	cwd := t.TempDir()
	foreign := filepath.Join(cwd, ".agents", "plugins", "multica-run")
	if err := os.MkdirAll(foreign, 0o755); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(foreign, "keep")
	if err := os.WriteFile(marker, []byte("user data"), 0o600); err != nil {
		t.Fatal(err)
	}
	ours := filepath.Join(t.TempDir(), "plugin.json")
	if err := os.WriteFile(ours, []byte(antigravityMcpManifest), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(ours, filepath.Join(foreign, "plugin.json")); err != nil {
		t.Skipf("symlink unsupported: %v", err)
	}
	if isAntigravityOwnedPlugin(foreign) {
		t.Fatal("a symlinked manifest must not count as owned")
	}
	if err := removeAntigravityMcpPlugin(foreign); err != nil {
		t.Fatalf("remove: %v", err)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("remove must leave a manifest-symlinked dir alone: %v", err)
	}
}

func TestAntigravityExecuteRemovesStalePluginOnEmptyConfig(t *testing.T) {
	t.Parallel()

	// Fix 2: a stale token-bearing copy from a crashed run must not survive
	// into a run whose config is empty — Execute removes our stale copy even
	// when the new config translates to nothing.
	fakePath := filepath.Join(t.TempDir(), "agy")
	writeTestExecutable(t, fakePath, []byte(fakeAgyStreamJSONScript()))
	backend, err := New("antigravity", Config{ExecutablePath: fakePath, Logger: quietAntigravityLogger()})
	if err != nil {
		t.Fatalf("new antigravity backend: %v", err)
	}
	cwd := t.TempDir()
	stale := filepath.Join(cwd, ".agents", "plugins", "multica-run")
	if err := os.MkdirAll(stale, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stale, "plugin.json"), []byte(antigravityMcpManifest), 0o600); err != nil {
		t.Fatal(err)
	}
	token := filepath.Join(stale, "mcp_config.json")
	if err := os.WriteFile(token, []byte(`{"mcpServers":{"old":{"command":"/bin/old"}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	session, err := backend.Execute(ctx, "prompt", ExecOptions{Cwd: cwd})
	if err != nil {
		t.Fatalf("execute: %v", err)
	}
	if result := drainAntigravitySession(t, session); result.Status != "completed" {
		t.Fatalf("status=%q error=%q", result.Status, result.Error)
	}
	if _, err := os.Stat(token); !os.IsNotExist(err) {
		t.Fatalf("stale token-bearing config survived a config-less run, stat err=%v", err)
	}
}

func TestAntigravityExecutePluginGoneBeforeResult(t *testing.T) {
	t.Parallel()

	// Fix 2: the token-bearing plugin is removed before the run result is
	// sent — a consumer acting on Result immediately after receive must never
	// observe it still on disk.
	fakePath := filepath.Join(t.TempDir(), "agy")
	writeTestExecutable(t, fakePath, []byte(fakeAgyMcpPluginProbeScript()))
	backend, err := New("antigravity", Config{ExecutablePath: fakePath, Logger: quietAntigravityLogger()})
	if err != nil {
		t.Fatalf("new antigravity backend: %v", err)
	}
	cwd := t.TempDir()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	session, err := backend.Execute(ctx, "prompt", ExecOptions{
		Cwd:       cwd,
		McpConfig: json.RawMessage(`{"mcpServers":{"a":{"command":"/bin/x"}}}`),
	})
	if err != nil {
		t.Fatalf("execute: %v", err)
	}
	pluginDir := filepath.Join(cwd, ".agents", "plugins", "multica-run")
	result := <-session.Result
	if result.Status != "completed" {
		for range session.Messages {
		}
		t.Fatalf("status=%q error=%q", result.Status, result.Error)
	}
	if _, err := os.Stat(pluginDir); !os.IsNotExist(err) {
		for range session.Messages {
		}
		t.Fatalf("plugin still on disk after Result was received, stat err=%v", err)
	}
	for range session.Messages {
	}
}

func TestWriteAntigravityMcpPluginReplacesStaleCopy(t *testing.T) {
	t.Parallel()

	// Simulates Execute's stale-replace: remove then write with new content.
	cwd := t.TempDir()
	first := json.RawMessage(`{"mcpServers":{"a":{"command":"/bin/old","env":{"T":"old"}}}}`)
	dir, err := writeAntigravityMcpPlugin(cwd, first, testAntigravityMcpLogger())
	if err != nil {
		t.Fatalf("first write: %v", err)
	}
	if err := removeAntigravityMcpPlugin(dir); err != nil {
		t.Fatalf("stale remove: %v", err)
	}
	second := json.RawMessage(`{"mcpServers":{"a":{"command":"/bin/new","env":{"T":"new"}}}}`)
	if _, err := writeAntigravityMcpPlugin(cwd, second, testAntigravityMcpLogger()); err != nil {
		t.Fatalf("second write: %v", err)
	}
	config, _ := os.ReadFile(filepath.Join(dir, "mcp_config.json"))
	if !strings.Contains(string(config), "/bin/new") || strings.Contains(string(config), "/bin/old") {
		t.Fatalf("stale config survived replace: %s", config)
	}
}

func drainAntigravitySession(t *testing.T, session *Session) Result {
	t.Helper()
	for range session.Messages {
	}
	select {
	case result, ok := <-session.Result:
		if !ok {
			t.Fatal("result channel closed without a value")
		}
		return result
	case <-time.After(10 * time.Second):
		t.Fatal("timeout waiting for result")
		return Result{}
	}
}

// The fake agy asserts the workspace plugin is present while it runs, then
// the test asserts it is gone after Execute returns: write before spawn,
// remove after the process tree exits, on the success path.
func fakeAgyMcpPluginProbeScript() string {
	return `#!/bin/sh
plugdir=""
prev=""
for a in "$@"; do
  if [ "$prev" = "--add-dir" ]; then plugdir="$a/.agents/plugins/multica-run"; fi
  prev="$a"
done
if [ ! -f "$plugdir/mcp_config.json" ]; then
  printf '%s\n' '{"event":"result","result":{"status":"ERROR","error":"mcp plugin missing"}}'
  exit 1
fi
if [ ! -f "$plugdir/.gitignore" ]; then
  printf '%s\n' '{"event":"result","result":{"status":"ERROR","error":".gitignore missing"}}}'
  exit 1
fi
printf '%s\n' '{"event":"result","result":{"status":"SUCCESS","response":"ok"}}}'
exit 0
`
}

func TestAntigravityExecuteWritesAndCleansMcpPlugin(t *testing.T) {
	t.Parallel()

	fakePath := filepath.Join(t.TempDir(), "agy")
	writeTestExecutable(t, fakePath, []byte(fakeAgyMcpPluginProbeScript()))
	backend, err := New("antigravity", Config{ExecutablePath: fakePath, Logger: quietAntigravityLogger()})
	if err != nil {
		t.Fatalf("new antigravity backend: %v", err)
	}
	cwd := t.TempDir()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	session, err := backend.Execute(ctx, "prompt", ExecOptions{
		Cwd:       cwd,
		McpConfig: json.RawMessage(`{"mcpServers":{"ask":{"command":"/bin/multica","args":["askplan-mcp"]}}}`),
	})
	if err != nil {
		t.Fatalf("execute: %v", err)
	}
	if result := drainAntigravitySession(t, session); result.Status != "completed" {
		t.Fatalf("status=%q error=%q", result.Status, result.Error)
	}
	if _, err := os.Stat(filepath.Join(cwd, ".agents")); !os.IsNotExist(err) {
		t.Fatalf("plugin tree must be removed after the run, stat err=%v", err)
	}
}

func TestAntigravityExecuteCleansStaleMcpPlugin(t *testing.T) {
	t.Parallel()

	fakePath := filepath.Join(t.TempDir(), "agy")
	writeTestExecutable(t, fakePath, []byte(fakeAgyMcpPluginProbeScript()))
	backend, err := New("antigravity", Config{ExecutablePath: fakePath, Logger: quietAntigravityLogger()})
	if err != nil {
		t.Fatalf("new antigravity backend: %v", err)
	}
	cwd := t.TempDir()
	stale := filepath.Join(cwd, ".agents", "plugins", "multica-run")
	if err := os.MkdirAll(stale, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stale, "plugin.json"), []byte(`{"name": "multica-run", "version": "0.0.1"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stale, "mcp_config.json"), []byte(`{"mcpServers":{"old":{"command":"/bin/old"}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	session, err := backend.Execute(ctx, "prompt", ExecOptions{
		Cwd:       cwd,
		McpConfig: json.RawMessage(`{"mcpServers":{"new":{"command":"/bin/new"}}}`),
	})
	if err != nil {
		t.Fatalf("execute: %v", err)
	}
	if result := drainAntigravitySession(t, session); result.Status != "completed" {
		t.Fatalf("status=%q error=%q", result.Status, result.Error)
	}
	if _, err := os.Stat(filepath.Join(cwd, ".agents")); !os.IsNotExist(err) {
		t.Fatalf("plugin tree (stale or new) must be gone after the run, stat err=%v", err)
	}
}

func TestAntigravityExecuteWithoutMcpWritesNothing(t *testing.T) {
	t.Parallel()

	fakePath := filepath.Join(t.TempDir(), "agy")
	writeTestExecutable(t, fakePath, []byte(fakeAgyStreamJSONScript()))
	backend, err := New("antigravity", Config{ExecutablePath: fakePath, Logger: quietAntigravityLogger()})
	if err != nil {
		t.Fatalf("new antigravity backend: %v", err)
	}
	cwd := t.TempDir()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	session, err := backend.Execute(ctx, "prompt", ExecOptions{Cwd: cwd})
	if err != nil {
		t.Fatalf("execute: %v", err)
	}
	drainAntigravitySession(t, session)
	if _, err := os.Stat(filepath.Join(cwd, ".agents")); !os.IsNotExist(err) {
		t.Fatalf("no McpConfig must write nothing, stat err=%v", err)
	}
}

// A start failure must return the error (not fall through to cmd.Process.Pid
// on a failed Start) and leave neither the per-run log file nor the
// workspace plugin behind. The executable is a script with a nonexistent
// interpreter: LookPath accepts it, Start fails, so the startOwnedProcessTree
// error path is exercised.
func TestAntigravityExecuteStartFailureCleansLogAndPlugin(t *testing.T) {
	// No t.Parallel: t.Setenv forbids it. The TMPDIR sandbox makes the log
	// assertion race-free against the rest of the suite.
	tmpLogs := t.TempDir()
	t.Setenv("TMPDIR", tmpLogs)
	fakePath := filepath.Join(t.TempDir(), "agy")
	writeTestExecutable(t, fakePath, []byte("#!/nonexistent-interpreter-xyz\nexit 0\n"))
	backend, err := New("antigravity", Config{ExecutablePath: fakePath, Logger: quietAntigravityLogger()})
	if err != nil {
		t.Fatalf("new antigravity backend: %v", err)
	}
	cwd := t.TempDir()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	_, err = backend.Execute(ctx, "prompt", ExecOptions{
		Cwd:       cwd,
		McpConfig: json.RawMessage(`{"mcpServers":{"ask":{"command":"/bin/multica","args":["askplan-mcp"]}}}`),
	})
	if err == nil || !strings.Contains(err.Error(), "start agy") {
		t.Fatalf("start failure must return the start error, got %v", err)
	}
	if _, statErr := os.Stat(filepath.Join(cwd, ".agents")); !os.IsNotExist(statErr) {
		t.Fatalf("plugin tree must be removed on start failure, stat err=%v", statErr)
	}
	entries, readErr := os.ReadDir(tmpLogs)
	if readErr != nil {
		t.Fatalf("read TMPDIR: %v", readErr)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), "multica-agy-log-") {
			t.Fatalf("per-run log file leaked on start failure: %s", e.Name())
		}
	}
}
