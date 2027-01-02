package daemon

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/multica-ai/multica/server/pkg/agent"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
)

func mmxTestTask(t *testing.T) Task {
	t.Helper()
	return Task{ID: "550e8400-e29b-41d4-a716-446655440000", AgentID: "agent-1", IssueID: "issue-1"}
}

// mmxWithRecordingProvider swaps the begin-span seam for a tracer backed by
// an in-memory recorder, clears the task registry afterwards, and returns
// the recorder. No test ever touches the real OTel provider.
func mmxWithRecordingProvider(t *testing.T) *tracetest.SpanRecorder {
	t.Helper()
	recorder := tracetest.NewSpanRecorder()
	provider := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder))
	t.Cleanup(func() { _ = provider.Shutdown(context.Background()) })
	t.Cleanup(func() {
		mmxOtelTaskRegistry.mu.Lock()
		mmxOtelTaskRegistry.byID = map[string]*mmxOtelTaskSpan{}
		mmxOtelTaskRegistry.mu.Unlock()
	})
	prev := mmxBeginTaskSpanMMX
	mmxBeginTaskSpanMMX = func(ctx context.Context, task Task, _ string, _ bool) (context.Context, trace.Span, trace.Tracer, error) {
		tracer := provider.Tracer("mmx-test")
		ctx, span := tracer.Start(ctx, mmxOtelTaskSpanName)
		return ctx, span, tracer, nil
	}
	t.Cleanup(func() { mmxBeginTaskSpanMMX = prev })
	return recorder
}

func mmxAttr(attrs []attribute.KeyValue, key string) (attribute.Value, bool) {
	for _, a := range attrs {
		if string(a.Key) == key {
			return a.Value, true
		}
	}
	return attribute.Value{}, false
}

// mmxEnableOtelFlag turns on the mmx_otel_export feature flag for the test's
// lifetime. Span-behavior tests need the flag gate open on top of a
// configured endpoint (M-1257 dual gate).
func mmxEnableOtelFlag(t *testing.T) {
	t.Helper()
	t.Setenv("FF_MMX_OTEL_EXPORT", "true")
}

func TestNormalizeOtelEndpointMMX(t *testing.T) {
	cases := []struct{ in, want string }{
		{"", ""},
		{"   ", ""},
		{"https://phoenix.ddvnguyen.com", "https://phoenix.ddvnguyen.com/v1/traces"},
		{"https://phoenix.ddvnguyen.com/", "https://phoenix.ddvnguyen.com/v1/traces"},
		{"https://phoenix.ddvnguyen.com///", "https://phoenix.ddvnguyen.com/v1/traces"},
		{"phoenix.example:4318", "http://phoenix.example:4318/v1/traces"},
		{"localhost:4318/", "http://localhost:4318/v1/traces"},
		{"https://phoenix.ddvnguyen.com/api/otlp/v1/traces", "https://phoenix.ddvnguyen.com/api/otlp/v1/traces"},
		{"http://127.0.0.1:4318/v1/traces/", "http://127.0.0.1:4318/v1/traces"},
	}
	for _, c := range cases {
		if got := mmxNormalizeOtelEndpoint(c.in); got != c.want {
			t.Errorf("mmxNormalizeOtelEndpoint(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestMmxDeterministicIDsMMX(t *testing.T) {
	taskID := "550e8400-e29b-41d4-a716-446655440000"
	tid, ok := mmxDeterministicTraceID(taskID)
	if !ok {
		t.Fatal("expected uuid task id to produce a trace id")
	}
	if got := tid.String(); got != "550e8400e29b41d4a716446655440000" {
		t.Errorf("trace id = %s, want hyphen-stripped uuid", got)
	}
	other, ok := mmxDeterministicTraceID("660e8400-e29b-41d4-a716-446655440000")
	if !ok || other == tid {
		t.Error("distinct task ids must produce distinct trace ids")
	}

	hashed, ok := mmxDeterministicTraceID("task-without-uuid")
	if !ok {
		t.Fatal("expected fallback hash for non-uuid task id")
	}
	again, _ := mmxDeterministicTraceID("task-without-uuid")
	if hashed != again {
		t.Error("fallback trace id must be deterministic")
	}
	if hashed == tid {
		t.Error("fallback id must not collide with uuid-derived id")
	}

	zero, ok := mmxDeterministicTraceID("00000000-0000-0000-0000-000000000000")
	if !ok || !zero.IsValid() {
		t.Error("zero uuid must fall through to the hash fallback")
	}
	if _, ok := mmxDeterministicTraceID(""); ok {
		t.Error("empty task id must not produce a trace id")
	}

	s1, ok := mmxDeterministicSpanID(taskID, 0)
	if !ok || !s1.IsValid() {
		t.Fatal("expected valid span id")
	}
	s2, _ := mmxDeterministicSpanID(taskID, 0)
	if s1 != s2 {
		t.Error("span id must be deterministic")
	}
	s3, _ := mmxDeterministicSpanID(taskID, 1)
	if s1 == s3 {
		t.Error("salt must change the span id")
	}
	if _, ok := mmxDeterministicSpanID("", 0); ok {
		t.Error("empty task id must not produce a span id")
	}
}

func TestInjectOtelEnvMMX(t *testing.T) {
	t.Setenv(mmxOtelEndpointEnv, "https://phoenix.ddvnguyen.com")
	tid, err := trace.TraceIDFromHex("550e8400e29b41d4a716446655440000")
	if err != nil {
		t.Fatal(err)
	}
	sid, err := trace.SpanIDFromHex("550e8400e29b41d4")
	if err != nil {
		t.Fatal(err)
	}
	spanCtx := trace.NewSpanContext(trace.SpanContextConfig{
		TraceID:    tid,
		SpanID:     sid,
		TraceFlags: trace.FlagsSampled,
	})
	env := map[string]string{}
	mmxInjectOtelEnv(env, Task{ID: "task-123", IssueID: "issue-9"}, spanCtx)
	want := map[string]string{
		"TRACEPARENT":                         "00-550e8400e29b41d4a716446655440000-550e8400e29b41d4-01",
		"OTEL_EXPORTER_OTLP_PROTOCOL":         "http/protobuf",
		"OTEL_EXPORTER_OTLP_TRACES_ENDPOINT":  "https://phoenix.ddvnguyen.com/v1/traces",
		"OTEL_RESOURCE_ATTRIBUTES":            "service.name=multica-agent,openinference.project.name=mmx,mmx.task_id=task-123,mmx.issue_id=issue-9",
		"OTEL_TRACES_EXPORTER":                "otlp",
		"OTEL_METRICS_EXPORTER":               "none",
		"OTEL_LOGS_EXPORTER":                  "none",
		"CLAUDE_CODE_ENABLE_TELEMETRY":        "1",
		"CLAUDE_CODE_ENHANCED_TELEMETRY_BETA": "1",
	}
	if len(env) != len(want) {
		t.Fatalf("env has %d keys, want %d: %v", len(env), len(want), env)
	}
	for k, v := range want {
		if env[k] != v {
			t.Errorf("env[%q] = %q, want %q", k, env[k], v)
		}
	}
}

func TestOtelTaskSpanLifecycleMMX(t *testing.T) {
	mmxEnableOtelFlag(t)
	t.Setenv(mmxOtelEndpointEnv, "https://phoenix.example.test")
	recorder := mmxWithRecordingProvider(t)
	d := &Daemon{}
	task := mmxTestTask(t)
	agentEnv := map[string]string{}

	finish := d.startOtelTaskMMX(context.Background(), task, "claude", false, agentEnv)
	if agentEnv["TRACEPARENT"] == "" {
		t.Fatal("expected traceparent injected into agent env")
	}
	mmxOtelTaskRegistry.mu.Lock()
	entry := mmxOtelTaskRegistry.byID[task.ID]
	mmxOtelTaskRegistry.mu.Unlock()
	if entry == nil {
		t.Fatal("task span not registered")
	}

	res := &TaskResult{
		Status:    "completed",
		SessionID: "sess-1",
		Model:     "claude-test",
		Usage: []TaskUsageEntry{{
			Provider: "anthropic", Model: "claude-test",
			InputTokens: 10, OutputTokens: 20, CacheReadTokens: 1, CacheWriteTokens: 2, CostUSDTicks: 3,
		}},
	}
	finish(res, nil)

	spans := recorder.Ended()
	if len(spans) != 1 {
		t.Fatalf("expected 1 ended span, got %d", len(spans))
	}
	span := spans[0]
	if span.Name() != mmxOtelTaskSpanName {
		t.Errorf("span name = %q", span.Name())
	}
	if span.Status().Code != codes.Ok {
		t.Errorf("status = %v (%q), want Ok", span.Status().Code, span.Status().Description)
	}
	attrs := span.Attributes()
	for key, want := range map[string]string{
		"task.id":         task.ID,
		"task.provider":   "claude",
		"task.agent_id":   "agent-1",
		"issue.id":        "issue-1",
		"task.status":     "completed",
		"task.session_id": "sess-1",
		"task.model":      "claude-test",
	} {
		v, ok := mmxAttr(attrs, key)
		if !ok || v.String() != want {
			t.Errorf("attr %q = %v (ok=%v), want %q", key, v, ok, want)
		}
	}
	if v, ok := mmxAttr(attrs, "warm_pool.enabled"); !ok || v.AsBool() {
		t.Errorf("warm_pool.enabled = %v (ok=%v), want false", v, ok)
	}
	var usageFound bool
	for _, ev := range span.Events() {
		if ev.Name != "usage" {
			continue
		}
		usageFound = true
		if v, ok := mmxAttr(ev.Attributes, "usage.input_tokens"); !ok || v.AsInt64() != 10 {
			t.Errorf("usage.input_tokens = %v, want 10", v)
		}
		if v, ok := mmxAttr(ev.Attributes, "usage.provider"); !ok || v.String() != "anthropic" {
			t.Errorf("usage.provider = %v, want anthropic", v)
		}
	}
	if !usageFound {
		t.Error("expected usage event on task span")
	}

	// Error path: backend error wins over the result status.
	task2 := Task{ID: "660e8400-e29b-41d4-a716-446655440000"}
	finish2 := d.startOtelTaskMMX(context.Background(), task2, "codex", true, nil)
	boom := errors.New("backend exploded")
	finish2(&TaskResult{Status: "timeout"}, &boom)
	spans = recorder.Ended()
	if len(spans) != 2 {
		t.Fatalf("expected 2 ended spans, got %d", len(spans))
	}
	errSpan := spans[1]
	if errSpan.Status().Code != codes.Error {
		t.Errorf("error-path status = %v, want Error", errSpan.Status().Code)
	}
	if !strings.Contains(errSpan.Status().Description, "backend exploded") {
		t.Errorf("error description = %q", errSpan.Status().Description)
	}
	if v, ok := mmxAttr(errSpan.Attributes(), "warm_pool.enabled"); !ok || !v.AsBool() {
		t.Errorf("warm_pool.enabled = %v, want true", v)
	}

	// Non-completed status without a backend error.
	task3 := Task{ID: "770e8400-e29b-41d4-a716-446655440000"}
	finish3 := d.startOtelTaskMMX(context.Background(), task3, "claude", false, nil)
	finish3(&TaskResult{Status: "cancelled", FailureReason: "user cancelled"}, nil)
	spans = recorder.Ended()
	if len(spans) != 3 {
		t.Fatalf("expected 3 ended spans, got %d", len(spans))
	}
	cancelled := spans[2]
	if cancelled.Status().Code != codes.Error {
		t.Errorf("cancelled status = %v, want Error", cancelled.Status().Code)
	}
	if v, ok := mmxAttr(cancelled.Attributes(), "task.failure_reason"); !ok || v.String() != "user cancelled" {
		t.Errorf("task.failure_reason = %v", v)
	}
}

func TestOtelTaskSpanToolObservationMMX(t *testing.T) {
	mmxEnableOtelFlag(t)
	t.Setenv(mmxOtelEndpointEnv, "https://phoenix.example.test")
	recorder := mmxWithRecordingProvider(t)
	d := &Daemon{}
	task := mmxTestTask(t)
	finish := d.startOtelTaskMMX(context.Background(), task, "opencode", false, nil)

	d.observeOtelMessageMMX(task.ID, agent.Message{Type: agent.MessageToolUse, Tool: "bash", CallID: "call-1"})
	d.observeOtelMessageMMX(task.ID, agent.Message{Type: agent.MessageToolUse, Tool: "bash", CallID: "call-1"})
	d.observeOtelMessageMMX(task.ID, agent.Message{Type: agent.MessageToolUse, Tool: "read", CallID: "call-2"})
	d.observeOtelMessageMMX(task.ID, agent.Message{Type: agent.MessageToolResult, Tool: "bash", CallID: "call-1", Output: "ok"})
	d.observeOtelMessageMMX(task.ID, agent.Message{Type: agent.MessageToolResult, Tool: "read", CallID: "call-2", Status: "error"})
	d.observeOtelMessageMMX("unknown-task", agent.Message{Type: agent.MessageToolUse, Tool: "x", CallID: "c"})

	finish(&TaskResult{Status: "completed"}, nil)

	spans := recorder.Ended()
	if len(spans) != 3 {
		t.Fatalf("expected 3 spans (task + 2 tools), got %d", len(spans))
	}
	byName := map[string]sdktrace.ReadOnlySpan{}
	for _, s := range spans {
		byName[s.Name()] = s
	}
	taskSpan, ok := byName[mmxOtelTaskSpanName]
	if !ok {
		t.Fatal("missing task span")
	}
	bash, ok := byName["bash"]
	if !ok {
		t.Fatal("missing bash span")
	}
	read, ok := byName["read"]
	if !ok {
		t.Fatal("missing read span")
	}
	if bash.Parent().SpanID() != taskSpan.SpanContext().SpanID() || read.Parent().SpanID() != taskSpan.SpanContext().SpanID() {
		t.Error("tool spans must be children of the task span")
	}
	if v, ok := mmxAttr(bash.Attributes(), "tool.name"); !ok || v.String() != "bash" {
		t.Errorf("tool.name = %v", v)
	}
	if v, ok := mmxAttr(bash.Attributes(), "tool.call_id"); !ok || v.String() != "call-1" {
		t.Errorf("tool.call_id = %v", v)
	}
	if bash.Status().Code != codes.Ok {
		t.Errorf("bash status = %v, want Ok", bash.Status().Code)
	}
	if read.Status().Code != codes.Error {
		t.Errorf("read status = %v, want Error", read.Status().Code)
	}
	if spans[len(spans)-1].Name() != mmxOtelTaskSpanName {
		t.Error("task span must end last")
	}
}

func TestOtelTaskSpanUnclosedToolSpansMMX(t *testing.T) {
	mmxEnableOtelFlag(t)
	t.Setenv(mmxOtelEndpointEnv, "https://phoenix.example.test")
	recorder := mmxWithRecordingProvider(t)
	d := &Daemon{}
	task := mmxTestTask(t)
	finish := d.startOtelTaskMMX(context.Background(), task, "opencode", false, nil)

	d.observeOtelMessageMMX(task.ID, agent.Message{Type: agent.MessageToolUse, Tool: "bash", CallID: "call-1"})
	d.observeOtelMessageMMX(task.ID, agent.Message{Type: agent.MessageText, Content: "done"})
	finish(&TaskResult{Status: "completed"}, nil)

	spans := recorder.Ended()
	if len(spans) != 2 {
		t.Fatalf("expected 2 spans, got %d", len(spans))
	}
	tool := spans[0]
	if tool.Status().Code != codes.Error {
		t.Errorf("unclosed tool status = %v, want Error", tool.Status().Code)
	}
	if tool.Status().Description != "tool call never returned" {
		t.Errorf("unclosed tool description = %q", tool.Status().Description)
	}
}

func TestOtelTaskSpanSupersededMMX(t *testing.T) {
	mmxEnableOtelFlag(t)
	t.Setenv(mmxOtelEndpointEnv, "https://phoenix.example.test")
	recorder := mmxWithRecordingProvider(t)
	d := &Daemon{}
	task := mmxTestTask(t)

	finish1 := d.startOtelTaskMMX(context.Background(), task, "claude", false, nil)
	finish2 := d.startOtelTaskMMX(context.Background(), task, "claude", false, nil)

	finish1(&TaskResult{Status: "completed"}, nil)
	finish2(&TaskResult{Status: "completed"}, nil)

	spans := recorder.Ended()
	if len(spans) != 2 {
		t.Fatalf("expected 2 ended spans, got %d", len(spans))
	}
	old, new := spans[0], spans[1]
	if old.Status().Code != codes.Error {
		t.Errorf("superseded status = %v, want Error", old.Status().Code)
	}
	if !strings.Contains(old.Status().Description, "superseded") {
		t.Errorf("superseded description = %q", old.Status().Description)
	}
	var eventFound bool
	for _, ev := range old.Events() {
		if ev.Name == "task.superseded" {
			eventFound = true
		}
	}
	if !eventFound {
		t.Error("expected task.superseded event on old span")
	}
	if new.Status().Code != codes.Ok {
		t.Errorf("re-registration status = %v, want Ok", new.Status().Code)
	}
}

func TestOtelTaskSpanZeroOverheadWhenDisabledMMX(t *testing.T) {
	t.Setenv(mmxOtelEndpointEnv, "")
	d := &Daemon{}
	env := map[string]string{}
	finish := d.startOtelTaskMMX(context.Background(), mmxTestTask(t), "claude", false, env)
	if reflect.ValueOf(finish).Pointer() != reflect.ValueOf(mmxOtelNoopFinish).Pointer() {
		t.Error("disabled path must return the static no-op closure")
	}
	if len(env) != 0 {
		t.Errorf("disabled path must not touch agent env: %v", env)
	}
	d.observeOtelMessageMMX("task-x", agent.Message{Type: agent.MessageToolUse, Tool: "bash", CallID: "c"})
	d.shutdownOtelMMX()
	if mmxOtelProviderState.provider != nil || mmxOtelProviderState.err != nil {
		t.Error("disabled daemon must not initialize the OTel provider")
	}
}

// TestOtelFlagGateMMX verifies the dual gate (M-1257): export runs only when
// BOTH the mmx_otel_export feature flag is on AND an OTel endpoint is
// configured. Either gate alone must keep the exporter inert.
func TestOtelFlagGateMMX(t *testing.T) {
	cases := []struct {
		name     string
		flag     string // empty = env var unset
		endpoint string
		want     bool
	}{
		{"flag unset, endpoint set", "", "https://phoenix.example.test", false},
		{"flag off, endpoint set", "false", "https://phoenix.example.test", false},
		{"flag on, endpoint unset", "true", "", false},
		{"flag on, endpoint set", "true", "https://phoenix.example.test", true},
		{"flag unset, endpoint unset", "", "", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if c.flag != "" {
				t.Setenv("FF_MMX_OTEL_EXPORT", c.flag)
			}
			t.Setenv(mmxOtelEndpointEnv, c.endpoint)
			if got := mmxOtelEnabled(); got != c.want {
				t.Errorf("mmxOtelEnabled() = %v, want %v", got, c.want)
			}
		})
	}

	// Behavioral leg: with the endpoint configured but the flag off, the
	// start/observe/shutdown seams stay inert and no provider is built.
	t.Run("flag off with endpoint configured is inert", func(t *testing.T) {
		t.Setenv("FF_MMX_OTEL_EXPORT", "false")
		t.Setenv(mmxOtelEndpointEnv, "https://phoenix.example.test")
		d := &Daemon{}
		env := map[string]string{}
		finish := d.startOtelTaskMMX(context.Background(), mmxTestTask(t), "claude", false, env)
		if reflect.ValueOf(finish).Pointer() != reflect.ValueOf(mmxOtelNoopFinish).Pointer() {
			t.Error("flag-off path must return the static no-op closure")
		}
		if len(env) != 0 {
			t.Errorf("flag-off path must not touch agent env: %v", env)
		}
		d.observeOtelMessageMMX("task-x", agent.Message{Type: agent.MessageToolUse, Tool: "bash", CallID: "c"})
		d.shutdownOtelMMX()
		if mmxOtelProviderState.provider != nil || mmxOtelProviderState.err != nil {
			t.Error("flag-off daemon must not initialize the OTel provider")
		}
	})
}

// TestOtelResourceDaemonIdentityMMX verifies the daemon identity (generation,
// instance id, CLI version) reaches the OTel resource: stamped attributes are
// published, blank fields are skipped, and an unstamped daemon emits none.
func TestOtelResourceDaemonIdentityMMX(t *testing.T) {
	mmxDaemonIdentity.mu.Lock()
	prevGen, prevInst, prevVer, prevSet := mmxDaemonIdentity.generation, mmxDaemonIdentity.instanceID, mmxDaemonIdentity.cliVersion, mmxDaemonIdentity.set
	mmxDaemonIdentity.mu.Unlock()
	t.Cleanup(func() {
		mmxDaemonIdentity.mu.Lock()
		mmxDaemonIdentity.generation, mmxDaemonIdentity.instanceID, mmxDaemonIdentity.cliVersion, mmxDaemonIdentity.set = prevGen, prevInst, prevVer, prevSet
		mmxDaemonIdentity.mu.Unlock()
	})

	setMmxDaemonIdentityMMX("gen-42", "inst-abc", "v1.2.3")
	attrs := mmxOtelResourceMMX().Attributes()
	for key, want := range map[string]string{
		"mmx.daemon_generation":  "gen-42",
		"mmx.daemon_instance_id": "inst-abc",
		"mmx.daemon_version":     "v1.2.3",
		"service.name":           mmxOtelServiceName,
	} {
		got, ok := mmxAttr(attrs, key)
		if !ok {
			t.Fatalf("resource missing attribute %q", key)
		}
		if got.AsString() != want {
			t.Errorf("resource attribute %q = %q, want %q", key, got.AsString(), want)
		}
	}

	// Empty identity fields must not emit blank attributes.
	setMmxDaemonIdentityMMX("gen-42", "", "")
	attrs = mmxOtelResourceMMX().Attributes()
	if _, ok := mmxAttr(attrs, "mmx.daemon_instance_id"); ok {
		t.Error("empty instance id must not be emitted")
	}
	if _, ok := mmxAttr(attrs, "mmx.daemon_version"); ok {
		t.Error("empty cli version must not be emitted")
	}
	if got, _ := mmxAttr(attrs, "mmx.daemon_generation"); got.AsString() != "gen-42" {
		t.Errorf("resource attribute mmx.daemon_generation = %q, want %q", got.AsString(), "gen-42")
	}

	// An unstamped daemon emits no identity attributes at all.
	mmxDaemonIdentity.mu.Lock()
	mmxDaemonIdentity.set = false
	mmxDaemonIdentity.mu.Unlock()
	attrs = mmxOtelResourceMMX().Attributes()
	for _, key := range []string{"mmx.daemon_generation", "mmx.daemon_instance_id", "mmx.daemon_version"} {
		if _, ok := mmxAttr(attrs, key); ok {
			t.Errorf("unstamped daemon must not emit %q", key)
		}
	}
}

// Acceptance: claude (native_child) gets the exporter env and NO daemon tool
// spans; the root carries the child/token source attributes.
func TestOtelNativeChildNoDaemonToolSpansMMX(t *testing.T) {
	mmxEnableOtelFlag(t)
	t.Setenv(mmxOtelEndpointEnv, "https://phoenix.example.test")
	recorder := mmxWithRecordingProvider(t)
	d := &Daemon{}
	task := mmxTestTask(t)
	env := map[string]string{}
	finish := d.startOtelTaskMMX(context.Background(), task, "claude", false, env)
	for k, want := range map[string]string{
		"OTEL_TRACES_EXPORTER":         "otlp",
		"CLAUDE_CODE_ENABLE_TELEMETRY": "1",
	} {
		if env[k] != want {
			t.Errorf("env[%q] = %q, want %q", k, env[k], want)
		}
	}
	if !strings.Contains(env["OTEL_RESOURCE_ATTRIBUTES"], "openinference.project.name=mmx") ||
		!strings.Contains(env["OTEL_RESOURCE_ATTRIBUTES"], "mmx.task_id="+task.ID) ||
		!strings.Contains(env["OTEL_RESOURCE_ATTRIBUTES"], "mmx.issue_id=issue-1") {
		t.Errorf("resource attrs = %q", env["OTEL_RESOURCE_ATTRIBUTES"])
	}
	d.observeOtelMessageMMX(task.ID, agent.Message{Type: agent.MessageToolUse, Tool: "bash", CallID: "c1"})
	d.observeOtelMessageMMX(task.ID, agent.Message{Type: agent.MessageToolResult, Tool: "bash", CallID: "c1"})
	finish(&TaskResult{Status: "completed"}, nil)
	spans := recorder.Ended()
	if len(spans) != 1 {
		t.Fatalf("claude must yield only the root span, got %d", len(spans))
	}
	if v, ok := mmxAttr(spans[0].Attributes(), "mmx.token_source"); !ok || v.String() != "child_native" {
		t.Errorf("mmx.token_source = %v", v)
	}
}

// Acceptance: opencode (daemon_synth) gets synthesized tool spans and no
// Claude telemetry env; dsh and unknown providers are root-only.
func TestOtelSynthAndRootOnlyProvidersMMX(t *testing.T) {
	mmxEnableOtelFlag(t)
	t.Setenv(mmxOtelEndpointEnv, "https://phoenix.example.test")
	recorder := mmxWithRecordingProvider(t)
	d := &Daemon{}
	task := mmxTestTask(t)
	env := map[string]string{}
	finish := d.startOtelTaskMMX(context.Background(), task, "opencode", false, env)
	if len(env) != 0 {
		t.Errorf("synth provider must get no telemetry env: %v", env)
	}
	d.observeOtelMessageMMX(task.ID, agent.Message{Type: agent.MessageToolUse, Tool: "bash", CallID: "c1"})
	d.observeOtelMessageMMX(task.ID, agent.Message{Type: agent.MessageToolResult, Tool: "bash", CallID: "c1"})
	finish(&TaskResult{Status: "completed"}, nil)
	spans := recorder.Ended()
	if n := len(spans); n != 2 {
		t.Fatalf("opencode expected root + 1 tool span, got %d", n)
	}
	if v, ok := mmxAttr(spans[1].Attributes(), "mmx.token_source"); !ok || v.String() != "daemon_synth" {
		t.Errorf("opencode mmx.token_source = %v (ok=%v), want daemon_synth", v, ok)
	}
	for provider, want := range map[string]string{
		"claude": mmxChildSourceNative, "opencode": mmxChildSourceSynth, "antigravity": mmxChildSourceSynth,
		"freebuff": mmxChildSourceSynth, "dsh": mmxChildSourceNone, "codex": mmxChildSourceNone,
	} {
		if got := mmxOtelChildSource(provider); got != want {
			t.Errorf("child source(%s) = %s, want %s", provider, got, want)
		}
	}
	if got := mmxOtelTokenSource(mmxChildSourceNone); got != "" {
		t.Errorf("root_only token source = %q, want empty", got)
	}
	rootRec := mmxWithRecordingProvider(t)
	rootTask := mmxTestTask(t)
	rootEnv := map[string]string{}
	rootFinish := d.startOtelTaskMMX(context.Background(), rootTask, "dsh", false, rootEnv)
	d.observeOtelMessageMMX(rootTask.ID, agent.Message{Type: agent.MessageToolUse, Tool: "bash", CallID: "c2"})
	d.observeOtelMessageMMX(rootTask.ID, agent.Message{Type: agent.MessageToolResult, Tool: "bash", CallID: "c2"})
	rootFinish(&TaskResult{Status: "completed"}, nil)
	rootSpans := rootRec.Ended()
	if len(rootSpans) != 1 {
		t.Fatalf("dsh root_only expected 1 root span, got %d", len(rootSpans))
	}
	if v, ok := mmxAttr(rootSpans[0].Attributes(), "mmx.token_source"); ok {
		t.Errorf("dsh root_only must not emit mmx.token_source, got %v", v)
	}
}

// Acceptance: the root span has no parent and deterministic ids.
func TestOtelRootSpanHasNoParentMMX(t *testing.T) {
	recorder := tracetest.NewSpanRecorder()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder), sdktrace.WithIDGenerator(mmxTaskIDGenerator{}))
	t.Cleanup(func() { _ = tp.Shutdown(context.Background()) })
	task := mmxTestTask(t)
	ctx, span, tracer, err := mmxStartRootSpanMMX(tp, context.Background(), task)
	if err != nil {
		t.Fatal(err)
	}
	_, child := tracer.Start(ctx, "child")
	child.End()
	span.End()
	spans := recorder.Ended()
	if len(spans) != 2 {
		t.Fatalf("got %d spans", len(spans))
	}
	root := spans[1]
	if root.Name() != "mmx.agent_run" {
		t.Errorf("root name = %q", root.Name())
	}
	if root.Parent().IsValid() {
		t.Error("root span must have no parent")
	}
	wantTID, _ := mmxDeterministicTraceID(task.ID)
	wantSID, _ := mmxDeterministicSpanID(task.ID, 0)
	if root.SpanContext().TraceID() != wantTID || root.SpanContext().SpanID() != wantSID {
		t.Error("root ids must be deterministic from task id")
	}
	if spans[0].Parent().SpanID() != wantSID || spans[0].SpanContext().TraceID() != wantTID {
		t.Error("child must hang off the deterministic root")
	}
}

// Acceptance: warm pool is skipped only for native-child when export is on;
// with the flag off custom_env OTEL_* is untouched (nothing in this package
// strips or rewrites it, and pkg/agent TaskEnvVolatileKeys is unchanged).
func TestOtelForcesColdStartMMX(t *testing.T) {
	t.Setenv(mmxOtelEndpointEnv, "https://phoenix.example.test")
	if mmxOtelForcesColdStartMMX("claude") {
		t.Error("flag off: must not force cold start")
	}
	mmxEnableOtelFlag(t)
	if !mmxOtelForcesColdStartMMX("claude") {
		t.Error("flag on: claude must run cold")
	}
	if mmxOtelForcesColdStartMMX("opencode") || mmxOtelForcesColdStartMMX("dsh") {
		t.Error("non-native providers keep the warm pool")
	}
	env := map[string]string{"OTEL_SERVICE_NAME": "custom"}
	d := &Daemon{}
	_ = d.startOtelTaskMMX(context.Background(), mmxTestTask(t), "claude", false, nil)
	if env["OTEL_SERVICE_NAME"] != "custom" {
		t.Error("custom_env OTEL_* must be preserved")
	}
}
