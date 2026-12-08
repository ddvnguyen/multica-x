package agent

import (
	"context"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

// collectAdapterTelemetry returns a callback appending to got, safe for
// concurrent replay from any reader goroutine.
func collectAdapterTelemetry() (func(StepTelemetry), *[]StepTelemetry, *sync.Mutex) {
	var mu sync.Mutex
	var got []StepTelemetry
	return func(s StepTelemetry) {
		mu.Lock()
		defer mu.Unlock()
		got = append(got, s)
	}, &got, &mu
}

func adapterTelemetryKinds(got []StepTelemetry) map[string]int {
	kinds := map[string]int{}
	for _, s := range got {
		kinds[s.EventKind]++
	}
	return kinds
}

// TestCodexStepTelemetryEmitsAssistantPerUsageNotification pins the Phase 2b
// wiring: each thread/tokenUsage/updated notification records one assistant
// event carrying that notification's delta (not the cumulative total), and a
// duplicate snapshot (zero delta) records nothing.
func TestCodexStepTelemetryEmitsAssistantPerUsageNotification(t *testing.T) {
	t.Parallel()

	c, _, _ := newTestCodexClient(t)
	c.stepModel = "codex-model"
	c.setActiveTurnID("turn-1")

	usageParams := func(input, output, cached int64) map[string]any {
		return map[string]any{
			"turnId": "turn-1",
			"tokenUsage": map[string]any{
				"total": map[string]any{
					"inputTokens": input, "outputTokens": output, "cachedInputTokens": cached,
				},
				"last": map[string]any{
					"inputTokens": input, "outputTokens": output, "cachedInputTokens": cached,
				},
			},
		}
	}
	c.updateThreadTokenUsage(usageParams(1100, 60, 400))
	// A resumed-thread replay of the same cumulative snapshot contributes a
	// zero delta and must not record a second event.
	c.updateThreadTokenUsage(usageParams(1100, 60, 400))
	// A later snapshot advances the total and records the incremental delta.
	c.updateThreadTokenUsage(map[string]any{
		"turnId": "turn-1",
		"tokenUsage": map[string]any{
			"total": map[string]any{
				"inputTokens": int64(1500), "outputTokens": int64(90), "cachedInputTokens": int64(400),
			},
			"last": map[string]any{
				"inputTokens": int64(400), "outputTokens": int64(30), "cachedInputTokens": int64(0),
			},
		},
	})

	c.stepTelemetryMu.Lock()
	got := append([]StepTelemetry(nil), c.stepTelemetry...)
	c.stepTelemetryMu.Unlock()
	if len(got) != 2 {
		t.Fatalf("recorded %d step events, want 2 (initial + delta, no duplicate)", len(got))
	}
	first := got[0]
	if first.EventKind != "assistant" || first.Model != "codex-model" {
		t.Fatalf("first event = %+v, want assistant/codex-model", first)
	}
	// codexPlainInputTokens strips the cached read from the input total.
	if first.Usage.InputTokens != 700 || first.Usage.OutputTokens != 60 || first.Usage.CacheReadTokens != 400 {
		t.Fatalf("first event usage = %+v, want per-step delta {700 60 400 0}", first.Usage)
	}
	if want := int64(700 + 400); first.ContextTokens != want {
		t.Fatalf("first event context_tokens = %d, want %d", first.ContextTokens, want)
	}
	second := got[1]
	if second.StepIndex != 1 {
		t.Fatalf("second step index = %d, want 1", second.StepIndex)
	}
	if second.Usage.InputTokens != 400 || second.Usage.OutputTokens != 30 {
		t.Fatalf("second event usage = %+v, want incremental delta {400 30 0 0}", second.Usage)
	}
	if kinds := adapterTelemetryKinds(got); kinds["compaction"] != 0 {
		t.Fatalf("codex protocol emits no compaction event, got kinds %v", kinds)
	}
}

// TestCodexStepTelemetryAttributionDefaultsUnknown pins the "unknown" model
// fallback when the run relies on Codex's default model.
func TestCodexStepTelemetryAttributionDefaultsUnknown(t *testing.T) {
	t.Parallel()

	if got := codexTelemetryModel(""); got != "unknown" {
		t.Fatalf("codexTelemetryModel(\"\") = %q, want unknown", got)
	}
	if got := codexTelemetryModel("gpt-5"); got != "gpt-5" {
		t.Fatalf("codexTelemetryModel(gpt-5) = %q, want gpt-5", got)
	}
}

// TestAntigravityStepTelemetryEmitsPerDoneStep drives a two-step stream-json
// fixture through Execute and pins: one assistant event per DONE step with
// that step's own usage (not the cumulative result.usage), plus a single
// run-level result snapshot.
func TestAntigravityStepTelemetryEmitsPerDoneStep(t *testing.T) {
	t.Parallel()

	fakePath := t.TempDir() + "/agy"
	writeTestExecutable(t, fakePath, []byte(fakeAgyStreamJSONScript()))

	backend, err := New("antigravity", Config{ExecutablePath: fakePath, Logger: quietAntigravityLogger()})
	if err != nil {
		t.Fatalf("new antigravity backend: %v", err)
	}
	onStep, got, mu := collectAdapterTelemetry()
	session, err := backend.Execute(t.Context(), "prompt-ignored", ExecOptions{OnStepTelemetry: onStep})
	if err != nil {
		t.Fatalf("execute: %v", err)
	}
	for range session.Messages {
	}
	result, ok := <-session.Result
	if !ok {
		t.Fatal("result channel closed without a value")
	}
	if result.Status != "completed" {
		t.Fatalf("status = %q, want completed", result.Status)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(*got) != 3 {
		t.Fatalf("emitted %d step events, want 3 (2 assistant + 1 result): %+v", len(*got), *got)
	}
	first, second, last := (*got)[0], (*got)[1], (*got)[2]
	if first.EventKind != "assistant" || second.EventKind != "assistant" || last.EventKind != "result" {
		t.Fatalf("event kinds = %q %q %q, want assistant assistant result",
			first.EventKind, second.EventKind, last.EventKind)
	}
	// Per-step deltas: step 2 reports its own 1000/50/400, step 3 its own
	// 100/4 — never the 5000-input cumulative result.usage.
	if first.Usage.InputTokens != 1000 || first.Usage.OutputTokens != 50 || first.Usage.CacheReadTokens != 400 {
		t.Fatalf("first assistant usage = %+v, want step 2 delta", first.Usage)
	}
	if want := int64(1000 + 400); first.ContextTokens != want {
		t.Fatalf("first assistant context_tokens = %d, want %d", first.ContextTokens, want)
	}
	if second.Usage.InputTokens != 100 || second.Usage.OutputTokens != 4 {
		t.Fatalf("second assistant usage = %+v, want step 3 delta", second.Usage)
	}
	if first.Model == "" || first.Model != second.Model || second.Model != last.Model {
		t.Fatalf("models diverge across events: %q %q %q", first.Model, second.Model, last.Model)
	}
	if last.Usage.InputTokens != 1100 || last.Usage.OutputTokens != 54 || last.Usage.CacheReadTokens != 400 {
		t.Fatalf("result usage = %+v, want deduplicated step sum {1100 54 400 0}", last.Usage)
	}
}

// TestOpencodeStepTelemetryEmitsPerStepFinish drives a two-step stream
// through processEventsWithTelemetry and pins one assistant event per
// usage-bearing step_finish (per-step delta, never the accumulated total).
func TestOpencodeStepTelemetryEmitsPerStepFinish(t *testing.T) {
	t.Parallel()

	b := &opencodeBackend{cfg: Config{Logger: quietAntigravityLogger(), BuiltinRuntime: true, CLIVersion: "1.18.31"}}
	const stream = `{"type":"step_start","sessionID":"ses","part":{"type":"step-start"}}
{"type":"step_finish","sessionID":"ses","part":{"type":"step-finish","reason":"tool-calls","tokens":{"total":1050,"input":200,"output":30,"reasoning":20,"cache":{"read":600,"write":200}}}}
{"type":"step_start","sessionID":"ses","part":{"type":"step-start"}}
{"type":"step_finish","sessionID":"ses","part":{"type":"step-finish","reason":"stop","tokens":{"total":530,"input":100,"output":10,"reasoning":5,"cache":{"read":50,"write":25}}}}
`
	ch := make(chan Message, 32)
	result := b.processEventsWithTelemetry(strings.NewReader(stream), ch, "opencode-model")
	close(ch)
	if result.status != "completed" {
		t.Fatalf("status = %q, want completed", result.status)
	}
	if len(result.stepTelemetry) != 2 {
		t.Fatalf("recorded %d step events, want 2: %+v", len(result.stepTelemetry), result.stepTelemetry)
	}
	first, second := result.stepTelemetry[0], result.stepTelemetry[1]
	if first.EventKind != "assistant" || first.Model != "opencode-model" {
		t.Fatalf("first event = %+v, want assistant/opencode-model", first)
	}
	// 1.18.31 convention: reasoning is separate from output, so the
	// normalizer adds it (30+20=50).
	if first.Usage.InputTokens != 200 || first.Usage.OutputTokens != 50 ||
		first.Usage.CacheReadTokens != 600 || first.Usage.CacheWriteTokens != 200 {
		t.Fatalf("first usage = %+v, want per-step delta {200 50 600 200}", first.Usage)
	}
	if want := int64(200 + 600 + 200); first.ContextTokens != want {
		t.Fatalf("first context_tokens = %d, want %d", first.ContextTokens, want)
	}
	if second.StepIndex != 1 {
		t.Fatalf("second step index = %d, want 1", second.StepIndex)
	}
	if second.Usage.InputTokens != 100 || second.Usage.OutputTokens != 15 {
		t.Fatalf("second usage = %+v, want per-step delta {100 15 50 25}", second.Usage)
	}
}

// TestOpencodeStepTelemetryOmitsVoidSteps pins that a step_finish with no
// reported tokens records no assistant event — an empty step is a dead
// provider stream, not a model step.
func TestOpencodeStepTelemetryOmitsVoidSteps(t *testing.T) {
	t.Parallel()

	b := &opencodeBackend{cfg: Config{Logger: quietAntigravityLogger()}}
	const stream = `{"type":"step_start","sessionID":"ses","part":{"type":"step-start"}}
{"type":"step_finish","sessionID":"ses","part":{"type":"step-finish","reason":"unknown","tokens":{"total":0,"input":0,"output":0}}}
`
	ch := make(chan Message, 32)
	result := b.processEventsWithTelemetry(strings.NewReader(stream), ch, "m")
	close(ch)
	if len(result.stepTelemetry) != 0 {
		t.Fatalf("recorded %d step events for a void step, want 0", len(result.stepTelemetry))
	}
}

// TestPiStepTelemetryEmitsDeltaPerTurnEnd pins the cumulative-to-delta
// conversion: two turn_end events with cumulative usage (100/20, then 300/50)
// emit assistant events carrying the per-turn deltas (100/20, then 200/30).
func TestPiStepTelemetryEmitsDeltaPerTurnEnd(t *testing.T) {
	t.Parallel()

	if runtime.GOOS == "windows" {
		t.Skip("shell-script fixture is POSIX-only")
	}

	events := []string{
		`{"type":"turn_start"}`,
		`{"type":"turn_end","message":{"role":"assistant","model":"pi-model","usage":{"input":100,"output":20,"cacheRead":10,"cacheWrite":5}}}`,
		`{"type":"turn_start"}`,
		`{"type":"turn_end","message":{"role":"assistant","model":"pi-model","usage":{"input":300,"output":50,"cacheRead":30,"cacheWrite":15}}}`,
	}
	fakePath := filepath.Join(t.TempDir(), "pi")
	writeTestExecutable(t, fakePath, []byte(piEventStreamScript(events)))

	backend, err := New("pi", Config{ExecutablePath: fakePath, Logger: quietAntigravityLogger()})
	if err != nil {
		t.Fatalf("new pi backend: %v", err)
	}
	onStep, got, mu := collectAdapterTelemetry()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	session, err := backend.Execute(ctx, "prompt-ignored", ExecOptions{Timeout: 5 * time.Second, OnStepTelemetry: onStep})
	if err != nil {
		t.Fatalf("execute: %v", err)
	}
	for range session.Messages {
	}
	result, ok := <-session.Result
	if !ok {
		t.Fatal("result channel closed without a value")
	}
	if result.Status != "completed" {
		t.Fatalf("status = %q, want completed (error=%q)", result.Status, result.Error)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(*got) != 3 {
		t.Fatalf("emitted %d step events, want 3 (2 assistant + 1 result): %+v", len(*got), *got)
	}
	first, second, last := (*got)[0], (*got)[1], (*got)[2]
	if first.EventKind != "assistant" || second.EventKind != "assistant" || last.EventKind != "result" {
		t.Fatalf("event kinds = %q %q %q, want assistant assistant result",
			first.EventKind, second.EventKind, last.EventKind)
	}
	if first.Model != "pi-model" || second.Model != "pi-model" {
		t.Fatalf("assistant models = %q %q, want pi-model", first.Model, second.Model)
	}
	// Pi reports cumulative turn usage: the first event carries the full
	// first-turn counters, the second only the delta since the first.
	if first.Usage.InputTokens != 100 || first.Usage.OutputTokens != 20 ||
		first.Usage.CacheReadTokens != 10 || first.Usage.CacheWriteTokens != 5 {
		t.Fatalf("first assistant usage = %+v, want first-turn counters {100 20 10 5}", first.Usage)
	}
	if want := int64(100 + 10 + 5); first.ContextTokens != want {
		t.Fatalf("first context_tokens = %d, want %d", first.ContextTokens, want)
	}
	if second.StepIndex != 1 {
		t.Fatalf("second step index = %d, want 1", second.StepIndex)
	}
	if second.Usage.InputTokens != 200 || second.Usage.OutputTokens != 30 ||
		second.Usage.CacheReadTokens != 20 || second.Usage.CacheWriteTokens != 10 {
		t.Fatalf("second assistant usage = %+v, want per-turn delta {200 30 20 10}", second.Usage)
	}
	if last.Usage.InputTokens == 0 || last.ContextTokens == 0 {
		t.Fatalf("result event must carry the run-level usage snapshot: %+v", last)
	}
}

// TestDshStepTelemetryEmitsPerUsageFrame drives a two-usage-frame bridge
// fixture through Execute and pins one assistant event per usage frame (that
// frame's own counters) plus a run-level result snapshot.
func TestDshStepTelemetryEmitsPerUsageFrame(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("shell fixture")
	}
	bin := writeDshFixture(t, `
if [ "$1" != "--profile" ] || [ "$2" != "multica" ] || [ "$3" != "--stdio" ]; then exit 9; fi
printf '%s\n' '{"v":1,"type":"ready","runtime":"dsh","plugin_version":"test","capabilities":{}}'
IFS= read -r command
case "$command" in *'"type":"execute"'*) ;; *) exit 8 ;; esac
printf '%s\n' '{"v":1,"type":"session","request_id":"task-2","session_id":"session-2","resumed":false}'
printf '%s\n' '{"v":1,"type":"usage","request_id":"task-2","provider":"deepseek-official","model":"deepseek-v4-flash","input_tokens":100,"output_tokens":20,"cache_read_tokens":10,"cache_write_tokens":5}'
printf '%s\n' '{"v":1,"type":"usage","request_id":"task-2","provider":"deepseek-official","model":"deepseek-v4-flash","input_tokens":50,"output_tokens":10,"cache_read_tokens":4,"cache_write_tokens":2}'
printf '%s\n' '{"v":1,"type":"result","request_id":"task-2","status":"completed","session_id":"session-2","output":"done","resume_rejected":false}'
`)
	b, err := New("dsh", Config{ExecutablePath: bin, TaskID: "task-2", Logger: quietAntigravityLogger()})
	if err != nil {
		t.Fatal(err)
	}
	onStep, got, mu := collectAdapterTelemetry()
	session, err := b.Execute(context.Background(), "say done",
		ExecOptions{Cwd: t.TempDir(), Timeout: 5 * time.Second, OnStepTelemetry: onStep})
	if err != nil {
		t.Fatal(err)
	}
	for range session.Messages {
	}
	result := <-session.Result
	if result.Status != "completed" {
		t.Fatalf("status = %q, want completed (error=%q)", result.Status, result.Error)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(*got) != 3 {
		t.Fatalf("emitted %d step events, want 3 (2 assistant + 1 result): %+v", len(*got), *got)
	}
	first, second, last := (*got)[0], (*got)[1], (*got)[2]
	if first.EventKind != "assistant" || second.EventKind != "assistant" || last.EventKind != "result" {
		t.Fatalf("event kinds = %q %q %q, want assistant assistant result",
			first.EventKind, second.EventKind, last.EventKind)
	}
	if first.Usage.InputTokens != 100 || first.Usage.OutputTokens != 20 ||
		first.Usage.CacheReadTokens != 10 || first.Usage.CacheWriteTokens != 5 {
		t.Fatalf("first assistant usage = %+v, want first frame counters", first.Usage)
	}
	if want := int64(100 + 10 + 5); first.ContextTokens != want {
		t.Fatalf("first context_tokens = %d, want %d", first.ContextTokens, want)
	}
	if second.StepIndex != 1 {
		t.Fatalf("second step index = %d, want 1", second.StepIndex)
	}
	if second.Usage.InputTokens != 50 || second.Usage.OutputTokens != 10 {
		t.Fatalf("second assistant usage = %+v, want second frame counters", second.Usage)
	}
	if last.Usage.InputTokens != 150 || last.Usage.OutputTokens != 30 {
		t.Fatalf("result usage = %+v, want accumulated {150 30 14 7}", last.Usage)
	}
}

// TestStepTelemetryNilCallbackDoesNotPanic pins the nil guard on every
// adapter: recording paths must never dereference opts.OnStepTelemetry, and
// Execute with a nil callback must behave exactly like before.
func TestStepTelemetryNilCallbackDoesNotPanic(t *testing.T) {
	t.Parallel()

	// opencode scanner path with nil model/callback.
	b := &opencodeBackend{cfg: Config{Logger: quietAntigravityLogger()}}
	const stream = `{"type":"step_start","sessionID":"ses","part":{"type":"step-start"}}
{"type":"step_finish","sessionID":"ses","part":{"type":"step-finish","reason":"stop","tokens":{"total":100,"input":80,"output":20}}}
`
	ch := make(chan Message, 32)
	result := b.processEventsWithTelemetry(strings.NewReader(stream), ch, "")
	close(ch)
	if len(result.stepTelemetry) != 1 {
		t.Fatalf("recorded %d step events, want 1", len(result.stepTelemetry))
	}

	// codex recording path with no callback wired.
	c, _, _ := newTestCodexClient(t)
	c.setActiveTurnID("turn-9")
	c.updateThreadTokenUsage(map[string]any{
		"turnId": "turn-9",
		"tokenUsage": map[string]any{
			"total": map[string]any{"inputTokens": int64(50), "outputTokens": int64(5)},
			"last":  map[string]any{"inputTokens": int64(50), "outputTokens": int64(5)},
		},
	})
	c.stepTelemetryMu.Lock()
	recorded := len(c.stepTelemetry)
	c.stepTelemetryMu.Unlock()
	if recorded != 1 {
		t.Fatalf("codex recorded %d events, want 1", recorded)
	}

	// dsh frame path with nil channel (detached recover) and no callback.
	state := &dshRunState{usage: make(map[string]TokenUsage)}
	handleDshFrame(dshFrame{
		Version: DshProtocolVersion, Type: "usage",
		Model: "m", InputTokens: 7, OutputTokens: 3,
	}, "", nil, state)
	if len(state.stepTelemetry) != 1 {
		t.Fatalf("dsh recorded %d events, want 1", len(state.stepTelemetry))
	}
}
