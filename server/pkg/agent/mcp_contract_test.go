package agent

import (
	"context"
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func testAntigravityMcpLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(&strings.Builder{}, nil))
}

// TestSupportedProvidersCarryMcpConfig is the M-659 contract: every provider
// for which SupportsTaskMCP is true must prove it through a fake CLI that a
// sentinel server survives the launch path. A supported provider whose probe
// is missing fails here, so a backend that claims support while ignoring
// McpConfig cannot land silently. Every probe below runs the real Execute
// (the one exception is pi, which runs Execute's own prepare step directly —
// see the probe) with a fake binary and asserts the sentinel is observable
// on the launch path. Backends whose MCP travels through an execenv preparer
// rather than Execute (cursor, openclaw, omp) prove it through full Prepare
// in server/internal/daemon/execenv (TestPrepareDeliversManagedMcpSentinel);
// they are listed, not probed, here.
func TestSupportedProvidersCarryMcpConfig(t *testing.T) {
	t.Parallel()

	const sentinel = `{"mcpServers":{"m659-sentinel":{"command":"sentinel-mcp","args":["serve"],"env":{"M659":"1"}}}}`

	// Probes that run a fake CLI through real Execute and assert the sentinel
	// is observable on the launch path. Each probe is self-contained so a
	// failure names the provider, not the harness.
	probes := map[string]func(t *testing.T){
		"antigravity": func(t *testing.T) {
			t.Helper()
			if runtime.GOOS == "windows" {
				t.Skip("shell-script fixture is POSIX-only")
			}
			capture := filepath.Join(t.TempDir(), "mcp_config.json")
			fakePath := filepath.Join(t.TempDir(), "agy")
			writeTestExecutable(t, fakePath, []byte(
				"#!/bin/sh\n"+
					`plugdir=""; prev=""`+"\n"+
					`for a in "$@"; do`+"\n"+
					`  if [ "$prev" = "--add-dir" ]; then plugdir="$a/.agents"; fi`+"\n"+
					`  prev="$a"`+"\n"+
					`done`+"\n"+
					`cp "$plugdir/mcp_config.json" "`+capture+`"`+"\n"+
					`printf '%s\n' '{"event":"result","result":{"status":"SUCCESS","response":"ok"}}'`+"\n"+
					"exit 0\n"))
			backend, err := New("antigravity", Config{ExecutablePath: fakePath, Logger: testAntigravityMcpLogger()})
			if err != nil {
				t.Fatalf("new antigravity backend: %v", err)
			}
			cwd := t.TempDir()
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			session, err := backend.Execute(ctx, "prompt", ExecOptions{Cwd: cwd, Timeout: 5 * time.Second, McpConfig: json.RawMessage(sentinel)})
			if err != nil {
				t.Fatalf("execute: %v", err)
			}
			for range session.Messages {
			}
			select {
			case result := <-session.Result:
				if result.Status != "completed" {
					t.Fatalf("status=%q error=%q", result.Status, result.Error)
				}
			case <-time.After(10 * time.Second):
				t.Fatal("timeout waiting for result")
			}
			data, err := os.ReadFile(capture)
			if err != nil || !strings.Contains(string(data), "m659-sentinel") {
				t.Fatalf("agy plugin config drops the sentinel: %v %v", data, err)
			}
		},
		"claude": func(t *testing.T) {
			t.Helper()
			if runtime.GOOS == "windows" {
				t.Skip("shell-script fixture is POSIX-only")
			}
			capture := filepath.Join(t.TempDir(), "mcp.json")
			argvFile := filepath.Join(t.TempDir(), "argv")
			fakePath := filepath.Join(t.TempDir(), "claude")
			writeTestExecutable(t, fakePath, []byte(
				"#!/bin/sh\n"+
					"IFS= read -r _\n"+
					`prev=""; for a in "$@"; do echo "$a" >> "`+argvFile+`"; if [ "$prev" = "--mcp-config" ]; then cp "$a" "`+capture+`"; fi; prev="$a"; done`+"\n"+
					`printf '%s\n' '{"type":"system","session_id":"ses-m659"}'`+"\n"+
					`printf '%s\n' '{"type":"result","subtype":"success","is_error":false,"session_id":"ses-m659","result":"ok"}'`+"\n"))
			backend, err := New("claude", Config{ExecutablePath: fakePath, Env: map[string]string{"IS_SANDBOX": "1"}, Logger: testAntigravityMcpLogger()})
			if err != nil {
				t.Fatalf("new claude backend: %v", err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			session, err := backend.Execute(ctx, "prompt", ExecOptions{Timeout: 5 * time.Second, McpConfig: json.RawMessage(sentinel)})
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
			data, err := os.ReadFile(capture)
			if err != nil || !strings.Contains(string(data), "m659-sentinel") {
				t.Fatalf("claude --mcp-config file drops the sentinel: %v %v", data, err)
			}
			argv, err := os.ReadFile(argvFile)
			if err != nil || !strings.Contains(string(argv), "--strict-mcp-config") {
				t.Fatalf("claude args drop strict mode for managed config: %v %v", argv, err)
			}
		},
		"codebuddy": func(t *testing.T) {
			t.Helper()
			if runtime.GOOS == "windows" {
				t.Skip("shell-script fixture is POSIX-only")
			}
			capture := filepath.Join(t.TempDir(), "mcp.json")
			fakePath := filepath.Join(t.TempDir(), "codebuddy")
			writeTestExecutable(t, fakePath, []byte(
				"#!/bin/sh\n"+
					"IFS= read -r _\n"+
					`prev=""; for a in "$@"; do if [ "$prev" = "--mcp-config" ]; then cp "$a" "`+capture+`"; fi; prev="$a"; done`+"\n"+
					`printf '%s\n' '{"type":"system","session_id":"ses-m659"}'`+"\n"+
					`printf '%s\n' '{"type":"result","subtype":"success","is_error":false,"session_id":"ses-m659","result":"ok"}'`+"\n"))
			backend, err := New("codebuddy", Config{ExecutablePath: fakePath, Logger: testAntigravityMcpLogger()})
			if err != nil {
				t.Fatalf("new codebuddy backend: %v", err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			session, err := backend.Execute(ctx, "prompt", ExecOptions{Timeout: 5 * time.Second, McpConfig: json.RawMessage(sentinel)})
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
			data, err := os.ReadFile(capture)
			if err != nil || !strings.Contains(string(data), "m659-sentinel") {
				t.Fatalf("codebuddy --mcp-config file drops the sentinel: %v %v", data, err)
			}
		},
		"qwen": func(t *testing.T) {
			t.Helper()
			if runtime.GOOS == "windows" {
				t.Skip("shell-script fixture is POSIX-only")
			}
			capture := filepath.Join(t.TempDir(), "mcp.json")
			fakePath := filepath.Join(t.TempDir(), "qwen")
			writeTestExecutable(t, fakePath, []byte(fakeQwenScript()))
			backend, err := New("qwen", Config{
				ExecutablePath: fakePath,
				Logger:         testAntigravityMcpLogger(),
				Env:            map[string]string{"QWEN_MCP_CAPTURE_FILE": capture},
			})
			if err != nil {
				t.Fatalf("new qwen backend: %v", err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			session, err := backend.Execute(ctx, "prompt", ExecOptions{Timeout: 5 * time.Second, McpConfig: json.RawMessage(sentinel)})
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
			data, err := os.ReadFile(capture)
			if err != nil || !strings.Contains(string(data), "m659-sentinel") {
				t.Fatalf("qwen --mcp-config file drops the sentinel: %v %v", data, err)
			}
		},
		"codex": func(t *testing.T) {
			t.Helper()
			if runtime.GOOS == "windows" {
				t.Skip("shell-script fixture is POSIX-only")
			}
			// ensureCodexMcpConfig runs before the protocol starts, so even a
			// fake that exits immediately proves the sentinel was
			// materialised: Execute must have written config.toml first.
			fakePath := writeFakeCodexAppServer(t, "exit 0\n")
			codexHome := t.TempDir()
			backend, err := New("codex", Config{
				ExecutablePath: fakePath,
				Logger:         testAntigravityMcpLogger(),
				Env:            map[string]string{"CODEX_HOME": codexHome},
			})
			if err != nil {
				t.Fatalf("new codex backend: %v", err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			session, err := backend.Execute(ctx, "prompt", ExecOptions{Timeout: 5 * time.Second, McpConfig: json.RawMessage(sentinel)})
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
			data, err := os.ReadFile(filepath.Join(codexHome, "config.toml"))
			if err != nil || !strings.Contains(string(data), "m659-sentinel") {
				t.Fatalf("codex config.toml drops the sentinel: %v %v", data, err)
			}
		},
		"opencode": func(t *testing.T) {
			t.Helper()
			capture := mcpContractRunTransportProbe(t, "opencode", sentinel)
			if !strings.Contains(capture, "m659-sentinel") {
				t.Fatalf("opencode OPENCODE_CONFIG_CONTENT drops the sentinel: %s", capture)
			}
		},
		"codearts": func(t *testing.T) {
			t.Helper()
			capture := mcpContractRunTransportProbe(t, "codearts", sentinel)
			if !strings.Contains(capture, "m659-sentinel") {
				t.Fatalf("codearts OPENCODE_CONFIG_CONTENT drops the sentinel: %s", capture)
			}
		},
		"dsh": func(t *testing.T) {
			t.Helper()
			if runtime.GOOS == "windows" {
				t.Skip("shell-script fixture is POSIX-only")
			}
			recordPath := filepath.Join(t.TempDir(), "stdin.log")
			bin := writeDshFixture(t, `
printf '%s\n' '{"v":1,"type":"ready","runtime":"dsh","plugin_version":"test","capabilities":{}}'
tee "`+recordPath+`" | {
IFS= read -r execute
printf '%s\n' '{"v":1,"type":"session","request_id":"task-m659","session_id":"session-m659","resumed":false}'
printf '%s\n' '{"v":1,"type":"result","request_id":"task-m659","status":"completed","session_id":"session-m659","output":"done","resume_rejected":false}'
}
`)
			backend, err := New("dsh", Config{ExecutablePath: bin, TaskID: "task-m659", Logger: testAntigravityMcpLogger()})
			if err != nil {
				t.Fatalf("new dsh backend: %v", err)
			}
			session, err := backend.Execute(context.Background(), "say done", ExecOptions{Cwd: t.TempDir(), Timeout: 5 * time.Second, McpConfig: json.RawMessage(sentinel)})
			if err != nil {
				t.Fatal(err)
			}
			for range session.Messages {
			}
			result := <-session.Result
			if result.Status != "completed" {
				t.Fatalf("bad result: %#v", result)
			}
			raw, err := os.ReadFile(recordPath)
			if err != nil || !strings.Contains(string(raw), "m659-sentinel") {
				t.Fatalf("dsh execute frame drops the sentinel: %v %v", raw, err)
			}
		},
		"pi": func(t *testing.T) {
			t.Helper()
			if runtime.GOOS == "windows" {
				t.Skip("shell-script fixture is POSIX-only")
			}
			// Real Execute with a fake pi: the fake reads the --extension
			// file Execute materialised and fails the run when the
			// sentinel is absent, so bypassing preparePiMcpExtension (or
			// dropping the --extension flag) fails the probe.
			fakePath := filepath.Join(t.TempDir(), "pi")
			writeTestExecutable(t, fakePath, []byte(
				"#!/bin/sh\n"+
					"cat > /dev/null\n"+
					`ext=""; prev=""; for a in "$@"; do if [ "$prev" = "--extension" ]; then ext="$a"; fi; prev="$a"; done`+"\n"+
					`if [ -z "$ext" ]; then exit 3; fi`+"\n"+
					`found=""; if [ -f "$ext" ]; then grep -q "m659-sentinel" "$ext" && found=1; else for f in "$ext"/*; do grep -q "m659-sentinel" "$f" && found=1; done; fi`+"\n"+
					`if [ -z "$found" ]; then exit 3; fi`+"\n"+
					`printf '%s\\n' '{"type":"turn_end","message":{"role":"assistant","content":"ok","model":"test"}}'`+"\n"))
			backend, err := New("pi", Config{ExecutablePath: fakePath, Logger: testAntigravityMcpLogger()})
			if err != nil {
				t.Fatalf("new pi backend: %v", err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			session, err := backend.Execute(ctx, "prompt-ignored", ExecOptions{Timeout: 5 * time.Second, McpConfig: json.RawMessage(sentinel)})
			if err != nil {
				t.Fatalf("execute: %v", err)
			}
			go func() {
				for range session.Messages {
				}
			}()
			select {
			case result := <-session.Result:
				if result.Status != "completed" {
					t.Fatalf("status=%q error=%q: extension with the sentinel never reached the launch", result.Status, result.Error)
				}
			case <-time.After(10 * time.Second):
				t.Fatal("timeout waiting for result")
			}
		},
		"zcode": func(t *testing.T) {
			t.Helper()
			if runtime.GOOS == "windows" {
				t.Skip("shell-script fixture is POSIX-only")
			}
			recordPath := filepath.Join(t.TempDir(), "requests.log")
			postSend := "      printf '{\"method\":\"session/event\",\"params\":{\"type\":\"turn.completed\",\"seq\":4,\"sessionId\":\"" + fakeZcodeSessionID + "\",\"payload\":{\"status\":\"completed\"}}}\\n'\n"
			script := "#!/bin/sh\n" +
				"while IFS= read -r line; do\n" +
				`  printf '%s\n' "$line" >> "` + recordPath + "\"\n" +
				"  id=$(printf '%s' \"$line\" | sed -n 's/.*\"id\":\\([0-9][0-9]*\\).*/\\1/p')\n" +
				"  case \"$line\" in\n" +
				"    *'\"method\":\"session/create\"'*)\n" +
				"      printf '{\"id\":%s,\"result\":{\"protocol\":{\"name\":\"ZCode Protocol\",\"version\":1},\"session\":{\"sessionId\":\"" + fakeZcodeSessionID + "\"}}}\\n' \"$id\"\n" +
				"      ;;\n" +
				"    *'\"method\":\"session/subscribe\"'*)\n" +
				"      printf '{\"id\":%s,\"result\":{\"sessionId\":\"" + fakeZcodeSessionID + "\",\"eventSeq\":0,\"events\":[]}}\\n' \"$id\"\n" +
				"      ;;\n" +
				"    *'\"method\":\"session/send\"'*)\n" +
				"      printf '{\"id\":%s,\"result\":{\"sessionId\":\"" + fakeZcodeSessionID + "\",\"accepted\":true,\"stateRevision\":1}}\\n' \"$id\"\n" +
				postSend +
				"      ;;\n" +
				"    *)\n" +
				"      if [ -n \"$id\" ]; then\n" +
				"        printf '{\"id\":%s,\"error\":{\"code\":-32603,\"message\":\"internal error\"}}\\n' \"$id\"\n" +
				"      fi\n" +
				"      ;;\n" +
				"  esac\n" +
				"done\n"
			bin := writeFakeZcodeScript(t, script)
			backend := newZcodeTestBackend(t, bin)
			session, err := backend.Execute(context.Background(), "ship it", ExecOptions{Timeout: 10 * time.Second, McpConfig: json.RawMessage(sentinel)})
			if err != nil {
				t.Fatalf("Execute: %v", err)
			}
			for range session.Messages {
			}
			<-session.Result
			raw, err := os.ReadFile(recordPath)
			if err != nil {
				t.Fatalf("read recorded requests: %v", err)
			}
			found := false
			for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
				if strings.Contains(line, `"method":"session/create"`) && strings.Contains(line, "m659-sentinel") {
					found = true
				}
			}
			if !found {
				t.Fatalf("zcode session/create drops the sentinel:\n%s", raw)
			}
		},
		"devin": mcpContractACPProbe("devin"),
		"dim": func(t *testing.T) {
			t.Helper()
			if runtime.GOOS == "windows" {
				t.Skip("shell-script fixture is POSIX-only")
			}
			// dim's fake speaks the full session/new + set_config_option +
			// set_model + prompt flow; the shared recording fake does not.
			requestsFile := filepath.Join(t.TempDir(), "requests.jsonl")
			fakePath := writeFakeDimScript(t, requestsFile)
			backend, err := New("dim", Config{
				ExecutablePath: fakePath,
				Logger:         testAntigravityMcpLogger(),
				Env:            map[string]string{"DIM_REQUESTS_FILE": requestsFile},
			})
			if err != nil {
				t.Fatalf("new dim backend: %v", err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			session, err := backend.Execute(ctx, "prompt-ignored", ExecOptions{
				Timeout:   10 * time.Second,
				McpConfig: json.RawMessage(sentinel),
			})
			if err != nil {
				t.Fatalf("execute: %v", err)
			}
			for range session.Messages {
			}
			select {
			case <-session.Result:
			case <-time.After(15 * time.Second):
				t.Fatal("timeout waiting for result")
			}
			raw, err := os.ReadFile(requestsFile)
			if err != nil {
				t.Fatalf("read recorded requests: %v", err)
			}
			found := false
			for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
				if strings.Contains(line, `"method":"session/new"`) && strings.Contains(line, "m659-sentinel") {
					found = true
				}
			}
			if !found {
				t.Fatalf("dim session/new drops the sentinel:\n%s", raw)
			}
		},
		"grok": func(t *testing.T) {
			t.Helper()
			if runtime.GOOS == "windows" {
				t.Skip("shell-script fixture is POSIX-only")
			}
			// grok requires the authenticate handshake before session/new;
			// the shared recording fake does not speak it.
			requestsFile := filepath.Join(t.TempDir(), "requests.jsonl")
			fakePath := filepath.Join(t.TempDir(), "grok")
			writeTestExecutable(t, fakePath, []byte(fakeGrokACPScript()))
			backend, err := New("grok", Config{
				ExecutablePath: fakePath,
				Logger:         testAntigravityMcpLogger(),
				Env:            map[string]string{"GROK_REQUESTS_FILE": requestsFile},
			})
			if err != nil {
				t.Fatalf("new grok backend: %v", err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			session, err := backend.Execute(ctx, "prompt-ignored", ExecOptions{
				Timeout:   10 * time.Second,
				McpConfig: json.RawMessage(sentinel),
			})
			if err != nil {
				t.Fatalf("execute: %v", err)
			}
			for range session.Messages {
			}
			select {
			case <-session.Result:
			case <-time.After(15 * time.Second):
				t.Fatal("timeout waiting for result")
			}
			raw, err := os.ReadFile(requestsFile)
			if err != nil {
				t.Fatalf("read recorded requests: %v", err)
			}
			found := false
			for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
				if strings.Contains(line, `"method":"session/new"`) && strings.Contains(line, "m659-sentinel") {
					found = true
				}
			}
			if !found {
				t.Fatalf("grok session/new drops the sentinel:\n%s", raw)
			}
		},
		"hermes":     mcpContractACPProbe("hermes"),
		"kimi":       mcpContractACPProbe("kimi"),
		"kiro":       mcpContractACPProbe("kiro"),
		"mcode":      mcpContractACPProbe("mcode"),
		"qoder":      mcpContractACPProbe("qoder"),
		"qoderclicn": mcpContractACPProbe("qoderclicn"),
		"qwenpaw":    mcpContractACPProbe("qwenpaw"),
		"reasonix":   mcpContractACPProbe("reasonix"),
		"traecli":    mcpContractACPProbe("traecli"),
	}

	// Providers whose MCP travels through an execenv preparer rather than
	// Execute, proven through full Prepare with the same sentinel in
	// server/internal/daemon/execenv (TestPrepareDeliversManagedMcpSentinel).
	// Listed here so the contract enumerates every supported provider in one
	// place.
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
}

// mcpContractACPProbe returns a probe that runs provider's real Execute
// against a recording fake CLI and asserts the sentinel reaches the session
// establishment frame (session/new, session/load or session/resume,
// whichever the backend sends fresh). Removing the backend's McpConfig use
// drops the sentinel and fails the probe.
func mcpContractACPProbe(provider string) func(t *testing.T) {
	return func(t *testing.T) {
		t.Helper()
		if runtime.GOOS == "windows" {
			t.Skip("shell-script fixture is POSIX-only")
		}
		const sentinel = `{"mcpServers":{"m659-sentinel":{"command":"sentinel-mcp","args":["serve"],"env":{"M659":"1"}}}}`
		recordPath := filepath.Join(t.TempDir(), "frames.jsonl")
		fakePath := filepath.Join(t.TempDir(), provider)
		writeTestExecutable(t, fakePath, []byte(fakeACPRecordingScript(recordPath, "ses-m659", `{}`)))
		backend, err := New(provider, Config{ExecutablePath: fakePath, Logger: testAntigravityMcpLogger()})
		if err != nil {
			t.Fatalf("new %s backend: %v", provider, err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		session, err := backend.Execute(ctx, "prompt-ignored", ExecOptions{
			Timeout:   10 * time.Second,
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
		case <-time.After(15 * time.Second):
			t.Fatal("timeout waiting for result")
		}
		for _, method := range []string{"session/new", "session/load", "session/resume"} {
			raw, err := os.ReadFile(recordPath)
			if err != nil {
				t.Fatalf("read recorded frames: %v", err)
			}
			if !strings.Contains(string(raw), `"`+method+`"`) {
				continue
			}
			frame := findRecordedFrame(t, recordPath, method)
			params, ok := frame["params"].(map[string]any)
			if !ok {
				t.Fatalf("%s has no params: %v", method, frame)
			}
			servers, ok := params["mcpServers"].([]any)
			if !ok || len(servers) == 0 {
				t.Fatalf("%s.mcpServers missing: %v", method, params["mcpServers"])
			}
			for _, s := range servers {
				entry, ok := s.(map[string]any)
				if ok && entry["name"] == "m659-sentinel" {
					return
				}
			}
			t.Fatalf("%s mcpServers lose the sentinel: %v", method, params["mcpServers"])
		}
		t.Fatalf("backend sent no session/new, session/load or session/resume")
	}
}

// mcpContractRunTransportProbe runs provider's real Execute through the
// opencode-style run transport (the test binary re-executed as the fake CLI)
// with a sentinel managed config and returns the OPENCODE_CONFIG_CONTENT
// the backend actually launched with. Removing the backend's McpConfig use
// drops the sentinel from the env content.
func mcpContractRunTransportProbe(t *testing.T, provider, sentinel string) string {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	capture := filepath.Join(dir, "env-content.txt")
	backend, err := New(provider, Config{
		ExecutablePath: self,
		Logger:         testAntigravityMcpLogger(),
		Env: map[string]string{
			opencodeStdinHelperEnv:      "1",
			opencodeStdinHelperArgvFile: filepath.Join(dir, "argv.txt"),
			opencodeStdinHelperInFile:   filepath.Join(dir, "stdin.txt"),
			opencodeStdinHelperEnvDump:  "OPENCODE_CONFIG_CONTENT=" + capture,
		},
	})
	if err != nil {
		t.Fatalf("new %s backend: %v", provider, err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	session, err := backend.Execute(ctx, "say done", ExecOptions{
		Cwd:       t.TempDir(),
		Timeout:   10 * time.Second,
		McpConfig: json.RawMessage(sentinel),
	})
	if err != nil {
		t.Fatalf("execute: %v", err)
	}
	for range session.Messages {
	}
	select {
	case result := <-session.Result:
		if result.Status != "completed" {
			t.Fatalf("status=%q error=%q", result.Status, result.Error)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("timeout waiting for result")
	}
	raw, err := os.ReadFile(capture)
	if err != nil {
		t.Fatalf("read env dump: %v", err)
	}
	return string(raw)
}
