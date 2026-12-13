package agent

import (
	"encoding/json"
	"log/slog"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/multica-ai/multica/server/pkg/taskfailure"
)

func TestOpencodeUsesACP(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		cfg  Config
		opts ExecOptions
		want bool
	}{
		{"1.x current", Config{BuiltinRuntime: true, CLIVersion: "1.19.4"}, ExecOptions{}, true},
		{"1.x first with effort option", Config{BuiltinRuntime: true, CLIVersion: "1.15.0"}, ExecOptions{}, true},
		{"1.x too old", Config{BuiltinRuntime: true, CLIVersion: "1.14.9"}, ExecOptions{}, false},
		{"2.x as reported", Config{BuiltinRuntime: true, CLIVersion: "opencode v2.2.0"}, ExecOptions{}, true},
		{"2.0.0", Config{BuiltinRuntime: true, CLIVersion: "opencode v2.0.0"}, ExecOptions{}, true},
		{"unknown version", Config{BuiltinRuntime: true}, ExecOptions{}, false},
		{"custom profile", Config{BuiltinRuntime: false, CLIVersion: "1.19.4"}, ExecOptions{}, false},
		{"launch prefix", Config{BuiltinRuntime: true, CLIVersion: "1.19.4", LaunchPrefix: []string{"--x"}}, ExecOptions{}, false},
		{"custom_args are run flags", Config{BuiltinRuntime: true, CLIVersion: "1.19.4"}, ExecOptions{CustomArgs: []string{"--agent", "plan"}}, false},
		{"forced run", Config{BuiltinRuntime: true, CLIVersion: "1.19.4", Env: map[string]string{opencodeTransportEnv: "RUN"}}, ExecOptions{}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got, reason := opencodeUsesACP(tc.cfg, tc.opts); got != tc.want {
				t.Fatalf("opencodeUsesACP = %v (%s), want %v", got, reason, tc.want)
			}
		})
	}
}

func TestOpencodeACPSplitModel(t *testing.T) {
	t.Parallel()
	cases := []struct{ model, level, wantModel, wantLevel string }{
		{"openai/gpt-5", "high", "openai/gpt-5", "high"},
		{"openai/gpt-5#max", "high", "openai/gpt-5", "max"},
		{"openai/gpt-5#", "high", "openai/gpt-5", "high"},
		{"", "high", "", "high"},
	}
	for _, tc := range cases {
		m, l := opencodeACPSplitModel(tc.model, tc.level)
		if m != tc.wantModel || l != tc.wantLevel {
			t.Fatalf("split(%q,%q) = %q,%q want %q,%q", tc.model, tc.level, m, l, tc.wantModel, tc.wantLevel)
		}
	}
}

func TestOpencodeACPMcpServers(t *testing.T) {
	t.Parallel()
	cfg := Config{Logger: slog.Default()}
	raw := json.RawMessage(`{"mcpServers":{
		"local":{"command":"node","args":["s.js"],"env":{"B":"2","A":"1"}},
		"remote":{"url":"https://example.invalid/mcp","headers":{"Authorization":"Bearer x"}},
		"off":{"command":"x","enabled":false}
	}}`)
	got, err := opencodeACPMcpServers(raw, cfg)
	if err != nil {
		t.Fatalf("translate: %v", err)
	}
	data, _ := json.Marshal(got)
	want := `[{"args":["s.js"],"command":"node","env":[{"name":"A","value":"1"},{"name":"B","value":"2"}],"name":"local"},` +
		`{"headers":[{"name":"Authorization","value":"Bearer x"}],"name":"remote","type":"http","url":"https://example.invalid/mcp"}]`
	if string(data) != want {
		t.Fatalf("servers =\n%s\nwant\n%s", data, want)
	}

	if _, err := opencodeACPMcpServers(json.RawMessage(`{"mcp":{"r":{"type":"remote","url":"https://x","oauth":{"clientId":"c"}}}}`), cfg); err == nil || !strings.Contains(err.Error(), "OAuth") {
		t.Fatalf("OAuth server must be refused, got %v", err)
	}
	if _, err := opencodeACPMcpServers(json.RawMessage(`{"mcp":{"inherited":{"enabled":false}}}`), cfg); err == nil {
		t.Fatal("bare enabled override must be refused")
	}
	if got, err := opencodeACPMcpServers(nil, cfg); err != nil || len(got) != 0 {
		t.Fatalf("empty config = %v, %v", got, err)
	}
}

func TestOpencodeExportTurnUsage(t *testing.T) {
	t.Parallel()
	v1 := `{"info":{"id":"ses"},"messages":[
		{"info":{"role":"user","time":{"created":200}}},
		{"info":{"role":"assistant","time":{"created":100},"tokens":{"input":1000,"output":1000,"reasoning":0,"cache":{"read":0,"write":0}}}},
		{"info":{"role":"assistant","time":{"created":201},"tokens":{"input":10,"output":5,"reasoning":3,"cache":{"read":7,"write":1}}}},
		{"info":{"role":"assistant","time":{"created":300},"tokens":{"input":20,"output":6,"reasoning":4,"cache":{"read":8,"write":0}}}}]}`
	got, err := opencodeExportTurnUsage([]byte(v1), 200, true)
	if err != nil {
		t.Fatal(err)
	}
	if want := (TokenUsage{InputTokens: 30, OutputTokens: 18, CacheReadTokens: 15, CacheWriteTokens: 1}); got != want {
		t.Fatalf("1.x usage = %+v want %+v", got, want)
	}

	// 2.x flattens message metadata and may print a banner before the JSON.
	v2 := "warning: banner\n" + `{"info":{"id":"ses"},"messages":[
		{"type":"model-switched","time":{"created":250}},
		{"type":"assistant","time":{"created":250},"tokens":{"input":9182,"output":55,"reasoning":256,"cache":{"read":3,"write":0}}},
		{"type":"assistant","time":{"created":260},"tokens":{"input":115,"output":8,"reasoning":17,"cache":{"read":9187,"write":0}}}]}`
	got, err = opencodeExportTurnUsage([]byte(v2), 200, false)
	if err != nil {
		t.Fatal(err)
	}
	if want := (TokenUsage{InputTokens: 9297, OutputTokens: 63, CacheReadTokens: 9190}); got != want {
		t.Fatalf("2.x usage = %+v want %+v", got, want)
	}

	if _, err := opencodeExportTurnUsage([]byte("not json"), 0, false); err == nil {
		t.Fatal("expected a parse error")
	}
}

// The run transport's 2.x tool_use part carries the call id as `id` (with the
// part id moved to `partID`); 1.x uses `callID`. Both must reach CallID.
func TestOpencodeToolUseCallIDBothMajors(t *testing.T) {
	t.Parallel()
	lines := map[string]string{
		"1.x": `{"type":"tool_use","sessionID":"s","part":{"id":"prt_1","type":"tool","tool":"task","callID":"call-v1","state":{"status":"completed","input":{},"output":"ok"}}}`,
		"2.x": `{"type":"tool_use","sessionID":"s","part":{"partID":"prt_2","type":"tool","id":"call-v2","tool":"subagent","state":{"status":"completed","input":{},"output":"ok"}}}`,
	}
	want := map[string]string{"1.x": "call-v1", "2.x": "call-v2"}
	for name, line := range lines {
		b := &opencodeBackend{cfg: Config{Logger: slog.Default()}}
		ch := make(chan Message, 8)
		b.processEvents(strings.NewReader(line+"\n"), ch)
		close(ch)
		var got []Message
		for m := range ch {
			got = append(got, m)
		}
		if len(got) != 2 || got[0].Type != MessageToolUse || got[1].Type != MessageToolResult {
			t.Fatalf("%s: messages = %+v", name, got)
		}
		if got[0].CallID != want[name] || got[1].CallID != want[name] {
			t.Fatalf("%s: call ids = %q/%q, want %q", name, got[0].CallID, got[1].CallID, want[name])
		}
	}
}

// A non-tool part's `id` is a part id, never a call id.
func TestOpencodeToolCallIDIgnoresNonToolParts(t *testing.T) {
	t.Parallel()
	if got := (opencodeEventPart{ID: "prt_x", Type: "text"}).toolCallID(); got != "" {
		t.Fatalf("toolCallID = %q, want empty", got)
	}
}

func TestOpencodeACPChildUpdate(t *testing.T) {
	t.Parallel()
	if !opencodeACPChildUpdate(json.RawMessage(`{"sessionUpdate":"agent_message_chunk","_meta":{"opencode/child-session":{"id":"ses_c"}}}`)) {
		t.Fatal("child update not recognised")
	}
	if opencodeACPChildUpdate(json.RawMessage(`{"sessionUpdate":"agent_message_chunk","_meta":{}}`)) {
		t.Fatal("parent update recognised as child")
	}
}

// opencodeRateLimitRetryParamsFrame is the notification params recorded from
// opencode v2.5.1 over `opencode acp` during an upstream 429 on
// opencode-go/beam-contributor (M-889): about 0.7 s after session/prompt the
// agent announces its scheduled retry, then the turn goes silent until
// nextRetryAt. The session id is a stand-in for the recording's; nothing else
// differs.
const opencodeRateLimitRetryParamsFrame = `{"sessionId":"ses_probe","update":{"sessionUpdate":"session_info_update","_meta":{"opencode/retry":{"attempt":2,"nextRetryAt":"2026-12-12T07:55:05.698Z","error":{"type":"provider.rate-limit","message":"Rate limit exceeded. Please try again later.","status":429,"response":{"body":"{\"error\":{\"type\":\"rate_limit_error\",\"message\":\"Rate limit exceeded. Please try again later.\"}}"},"retryAfterMs":58795000}}}}}`

func TestOpencodeACPRateLimitRetryParsesRecordedFrame(t *testing.T) {
	t.Parallel()
	retry, ok := opencodeACPRateLimitRetry(json.RawMessage(opencodeRateLimitRetryParamsFrame))
	if !ok {
		t.Fatal("recorded frame not recognised as a rate-limit retry")
	}
	if retry.attempt != 2 || retry.status != 429 || retry.errType != "provider.rate-limit" {
		t.Fatalf("retry = %+v", retry)
	}
	if retry.message != "Rate limit exceeded. Please try again later." {
		t.Fatalf("message = %q", retry.message)
	}
	if retry.retryAfter != 58795000*time.Millisecond {
		t.Fatalf("retryAfter = %s, want 58795000ms", retry.retryAfter)
	}
	if want := time.Date(2026, 12, 12, 7, 55, 5, 698000000, time.UTC); !retry.nextRetryAt.Equal(want) {
		t.Fatalf("nextRetryAt = %s, want %s", retry.nextRetryAt, want)
	}
}

func TestOpencodeACPRateLimitRetryRejectsOtherUpdates(t *testing.T) {
	t.Parallel()
	cases := map[string]string{
		"title update":         `{"sessionId":"s","update":{"sessionUpdate":"session_info_update","title":"Greeting"}}`,
		"cleared retry":        `{"sessionId":"s","update":{"sessionUpdate":"session_info_update","_meta":{"opencode/retry":null}}}`,
		"non-provider retry":   `{"sessionId":"s","update":{"sessionUpdate":"session_info_update","_meta":{"opencode/retry":{"attempt":3,"nextRetryAt":"2026-12-12T08:00:00Z","error":{"type":"queue.full","message":"busy","status":4290,"retryAfterMs":1000}}}}}`,
		"message chunk":        `{"sessionId":"s","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"hi"}}}`,
		"malformed retry meta": `{"sessionId":"s","update":{"sessionUpdate":"session_info_update","_meta":{"opencode/retry":"nope"}}}`,
		"not json":             `not json`,
	}
	for name, params := range cases {
		if retry, ok := opencodeACPRateLimitRetry(json.RawMessage(params)); ok {
			t.Errorf("%s: recognised as %+v, want rejection", name, retry)
		}
	}
	// A 529 counts as the same refusal class as a 429.
	ok529 := `{"sessionId":"s","update":{"sessionUpdate":"session_info_update","_meta":{"opencode/retry":{"attempt":2,"nextRetryAt":"2026-12-12T08:00:00Z","error":{"type":"provider.overloaded","message":"busy","status":529,"retryAfterMs":60000}}}}}`
	if retry, ok := opencodeACPRateLimitRetry(json.RawMessage(ok529)); !ok || retry.status != 529 || retry.serverError {
		t.Fatalf("529 overload frame: retry = %+v ok = %v, want explicit rate-limit class", retry, ok)
	}
}

// TestOpencodeACPRateLimitRetryParsesServerError is the M-914 acceptance
// case: an upstream 5xx retry is recognised (as the server-error class, not
// the rate-limit class) so a repeat can fail the turn instead of looping
// silently.
func TestOpencodeACPRateLimitRetryParsesServerError(t *testing.T) {
	t.Parallel()
	frame := `{"sessionId":"s","update":{"sessionUpdate":"session_info_update","_meta":{"opencode/retry":{"attempt":1,"nextRetryAt":"2026-12-12T08:00:10Z","error":{"type":"provider.internal-server-error","message":"boom","status":500,"retryAfterMs":10000}}}}}`
	retry, ok := opencodeACPRateLimitRetry(json.RawMessage(frame))
	if !ok {
		t.Fatal("500 frame not recognised as a provider retry")
	}
	if !retry.serverError || retry.status != 500 || retry.attempt != 1 {
		t.Fatalf("retry = %+v, want serverError class, status 500, attempt 1", retry)
	}
	if retry.retryAfter != 10*time.Second {
		t.Fatalf("retryAfter = %s, want 10s", retry.retryAfter)
	}
}

func TestOpencodeRateLimitFailureCarriesClassifierAndResetText(t *testing.T) {
	t.Parallel()
	retry, ok := opencodeACPRateLimitRetry(json.RawMessage(opencodeRateLimitRetryParamsFrame))
	if !ok {
		t.Fatal("recorded frame not recognised")
	}
	got := opencodeRateLimitFailure(retry)
	// 58795000ms = 16h 19m 55s, rounded UP so the cooldown never re-opens
	// the tier before the provider's window does.
	want := "opencode: provider rate limit (HTTP 429): Rate limit exceeded. Please try again later.; resets in 16h 20m"
	if got != want {
		t.Fatalf("failure text = %q\nwant %q", got, want)
	}
	// The phrase must stay parseable by the tier fail path. This mirrors
	// tierResetDurationPattern in internal/service/tier_reset.go — that
	// package's parser is unexported and importing it would cycle, so the
	// shape is asserted here against the same source text.
	resetPhrase := `resets in 16h 20m`
	durationPattern := regexp.MustCompile(`(?i)resets?\s+in\s+(?:(\d+)\s*d(?:ays?)?)?\s*(?:(\d+)\s*h(?:ours?)?)?\s*(?:(\d+)\s*m(?:in(?:ute)?s?)?)?`)
	if match := durationPattern.FindStringSubmatch(got); match == nil || match[0] != resetPhrase {
		t.Fatalf("reset phrase %q not matched by the tier reset duration pattern in %q", resetPhrase, got)
	}
	// The same text must classify into the capacity/rate-limit reason the
	// daemon's fail path reads — that is the bucket whose cooldown arms the
	// tier member until the reset phrase above fires.
	if got := taskfailure.Classify(want); got != taskfailure.ReasonAgentProviderCapacityOrRateLimit {
		t.Fatalf("Classify(%q) = %s, want %s", want, got, taskfailure.ReasonAgentProviderCapacityOrRateLimit)
	}
	// A refusal with no stated window keeps the classifier evidence and drops
	// the phrase, so the fail path falls back to its default cooldown.
	bare := opencodeRateLimitFailure(opencodeRateLimitRetry{status: 429, message: "slow down"})
	if bare != "opencode: provider rate limit (HTTP 429): slow down" {
		t.Fatalf("bare failure text = %q", bare)
	}
}

func TestOpencodeRateLimitFatalGate(t *testing.T) {
	t.Parallel()
	base := time.Date(2026, 12, 12, 7, 40, 0, 0, time.UTC)
	// Explicit 429/529 retries fail against the 45s fail-fast budget,
	// whether or not the run already produced output (M-914).
	rateLimited := func(d time.Duration) opencodeRateLimitRetry {
		return opencodeRateLimitRetry{status: 429, nextRetryAt: base.Add(d)}
	}
	serverErr := func(attempt int, d time.Duration) opencodeRateLimitRetry {
		return opencodeRateLimitRetry{status: 500, attempt: attempt, nextRetryAt: base.Add(d), serverError: true}
	}
	cases := []struct {
		name         string
		retry        opencodeRateLimitRetry
		lastMessage  time.Time
		silenceBound time.Duration
		want         bool
	}{
		{"429, retry beyond the 45s budget", rateLimited(15 * time.Minute), base, 150 * time.Second, true},
		{"429, retry inside the budget is absorbed", opencodeRateLimitRetry{status: 429, nextRetryAt: base.Add(30 * time.Second)}, base, 150 * time.Second, false},
		{"429, retryAfter beyond the budget fails without nextRetryAt", opencodeRateLimitRetry{status: 429, retryAfter: 60 * time.Second}, base, 150 * time.Second, true},
		{"429, short retryAfter is absorbed", opencodeRateLimitRetry{status: 429, retryAfter: 10 * time.Second}, base, 150 * time.Second, false},
		{"429, no stated wait is absorbed", opencodeRateLimitRetry{status: 429}, base, 150 * time.Second, false},
		{"529, retry beyond the budget", opencodeRateLimitRetry{status: 529, nextRetryAt: base.Add(time.Hour)}, base, 150 * time.Second, true},
		{"5xx first short backoff is absorbed", serverErr(1, 10*time.Second), base, 150 * time.Second, false},
		{"5xx repeat fails even on a short wait", serverErr(2, 10*time.Second), base, 150 * time.Second, true},
		{"5xx first wait past the budget fails", serverErr(1, 60*time.Second), base, 150 * time.Second, true},
		{"5xx long retryAfter fails", opencodeRateLimitRetry{status: 503, attempt: 1, retryAfter: 2 * time.Minute, serverError: true}, base, 150 * time.Second, true},
		{"watchdog disabled: no bound", rateLimited(15 * time.Minute), base, 0, false},
		{"bound measured from the newest message", rateLimited(15 * time.Minute), base.Add(15 * time.Minute), 150 * time.Second, false},
		{"newest message inside the budget absorbs", rateLimited(15 * time.Minute), base.Add(14*time.Minute + 30*time.Second), 150 * time.Second, false},
		{"newest message still outside the budget fails", rateLimited(15 * time.Minute), base.Add(14 * time.Minute), 150 * time.Second, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := opencodeRateLimitFatal(tc.retry, tc.lastMessage, tc.silenceBound); got != tc.want {
				t.Fatalf("opencodeRateLimitFatal = %v, want %v", got, tc.want)
			}
		})
	}
	if opencodeRetryFailoverBudget != 45*time.Second {
		t.Fatalf("opencodeRetryFailoverBudget = %s, want 45s (Owner 30–60s fail-fast window)", opencodeRetryFailoverBudget)
	}
}

// TestOpencodeServerErrorFailureClassifies is the M-914 acceptance case: an
// upstream 5xx failure renders into the provider_server_error bucket (not
// rate-limit, not unknown) so the failure surface names the real cause.
func TestOpencodeServerErrorFailureClassifies(t *testing.T) {
	t.Parallel()
	retry := opencodeRateLimitRetry{status: 500, attempt: 2, message: "boom", serverError: true}
	got := opencodeRateLimitFailure(retry)
	want := "opencode: provider error (HTTP 500): boom"
	if got != want {
		t.Fatalf("failure text = %q, want %q", got, want)
	}
	if got := taskfailure.Classify(got); got != taskfailure.ReasonAgentProviderServerError {
		t.Fatalf("Classify(%q) = %s, want %s", want, got, taskfailure.ReasonAgentProviderServerError)
	}
}
