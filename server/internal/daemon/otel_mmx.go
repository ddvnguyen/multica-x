package daemon

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"runtime/debug"
	"strings"
	"sync"
	"time"

	"github.com/multica-ai/multica/server/internal/featureflags"
	"github.com/multica-ai/multica/server/pkg/agent"
	"github.com/multica-ai/multica/server/pkg/featureflag"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	sdkresource "go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"
)

// OpenTelemetry tracing for agent tasks (M-1257 Stage 2A).
//
// The whole integration is gated on two conditions that must both hold: the
// fleet-wide mmx_otel_export feature flag is on AND MULTICA_OTEL_ENDPOINT is
// set. When either is missing, every entry point returns the shared static
// no-op closure and no OTel code path runs at all. New code lives in this file
// plus the *_mmx.go family; daemon.go carries only the hook lines that call
// into it.

const (
	mmxOtelEndpointEnv     = "MULTICA_OTEL_ENDPOINT"
	mmxOtelAuthTokenEnv    = "MULTICA_OTEL_AUTH_TOKEN"
	mmxOtelServiceName     = "multica-daemon"
	mmxOtelProjectName     = "mmx"
	mmxOtelTracerScopeName = "github.com/multica-ai/multica/server/internal/daemon"
	mmxOtelTaskSpanName    = "mmx.agent_run"
	mmxOtelShutdownBudget  = 5 * time.Second
)

// mmxOtelFlagProvider evaluates the fleet-wide mmx_otel_export flag from the
// process environment. The daemon has no featureflag.Service, so it reads the
// flag directly through EnvProvider (FF_MMX_OTEL_EXPORT). Default off.
var mmxOtelFlagProvider = featureflag.NewEnvProvider(featureflag.EnvOverridePrefix)

// mmxOtelFlagEnabled reports whether the fleet-wide export flag is on. A
// missing flag is off; only an explicit truthy value enables it.
func mmxOtelFlagEnabled() bool {
	decision, found := mmxOtelFlagProvider.Lookup(context.Background(), featureflags.MmxOtelExport)
	if !found {
		return false
	}
	return decision.Enabled
}

// mmxOtelEnabled is the dual gate for the whole integration: the fleet-wide
// flag must be on AND an OTLP endpoint must be configured. The flag is checked
// first so a disabled flag short-circuits without reading the endpoint env.
func mmxOtelEnabled() bool {
	return mmxOtelFlagEnabled() && mmxOtelEndpoint() != ""
}

func mmxOtelEndpoint() string {
	return strings.TrimSpace(os.Getenv(mmxOtelEndpointEnv))
}

// mmxNormalizeOtelEndpoint turns a user-supplied endpoint into a full
// OTLP/HTTP traces URL. otlptracehttp.WithEndpointURL uses the path as-is,
// so /v1/traces must already be present: bare hosts get it appended,
// anything that already carries a path is left untouched.
func mmxNormalizeOtelEndpoint(u string) string {
	u = strings.TrimSpace(u)
	if u == "" {
		return ""
	}
	if !strings.Contains(u, "://") {
		u = "http://" + u
	}
	u = strings.TrimRight(u, "/")
	rest := u[strings.Index(u, "://")+3:]
	if !strings.Contains(rest, "/") {
		return u + "/v1/traces"
	}
	return u
}

// mmxOtelHeaders builds auth headers for the OTLP exporter. An empty token
// yields nil so the exporter sends no Authorization header.
func mmxOtelHeaders() map[string]string {
	if tok := strings.TrimSpace(os.Getenv(mmxOtelAuthTokenEnv)); tok != "" {
		return map[string]string{"Authorization": "Bearer " + tok}
	}
	return nil
}

func mmxDaemonHostIDMMX() string {
	host, err := os.Hostname()
	if err != nil {
		return "unknown"
	}
	var b strings.Builder
	b.Grow(len(host))
	for _, r := range host {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_', r == '.':
			b.WriteRune(r)
		default:
			b.WriteByte('-')
		}
	}
	if b.Len() == 0 {
		return "unknown"
	}
	return b.String()
}

func mmxOtelServiceVersionMMX() string {
	if bi, ok := debug.ReadBuildInfo(); ok {
		if v := bi.Main.Version; v != "" && v != "(devel)" {
			return v
		}
	}
	return "dev"
}

// mmxDaemonIdentity carries the daemon's publishable identity as OTel resource
// attributes. initInstanceMMX stamps it once at startup, before the first task
// span, so the lazily built resource always sees a fully-populated identity.
var mmxDaemonIdentity struct {
	mu         sync.Mutex
	generation string
	instanceID string
	cliVersion string
	set        bool
}

// setMmxDaemonIdentityMMX publishes the daemon identity used as OTel resource
// attributes. Called once at startup from initInstanceMMX.
func setMmxDaemonIdentityMMX(generation, instanceID, cliVersion string) {
	mmxDaemonIdentity.mu.Lock()
	defer mmxDaemonIdentity.mu.Unlock()
	mmxDaemonIdentity.generation = generation
	mmxDaemonIdentity.instanceID = instanceID
	mmxDaemonIdentity.cliVersion = cliVersion
	mmxDaemonIdentity.set = true
}

func mmxOtelResourceMMX() *sdkresource.Resource {
	host, _ := os.Hostname()
	attrs := []attribute.KeyValue{
		attribute.String("service.name", mmxOtelServiceName),
		attribute.String("service.version", mmxOtelServiceVersionMMX()),
		attribute.String("host.id", mmxDaemonHostIDMMX()),
		attribute.String("host.name", host),
		attribute.String("openinference.project.name", mmxOtelProjectName),
	}
	// Publish the daemon identity when it has been stamped at startup. Empty
	// values are skipped so a partially-populated daemon emits no blank attrs.
	mmxDaemonIdentity.mu.Lock()
	if mmxDaemonIdentity.set {
		if mmxDaemonIdentity.generation != "" {
			attrs = append(attrs, attribute.String("mmx.daemon_generation", mmxDaemonIdentity.generation))
		}
		if mmxDaemonIdentity.instanceID != "" {
			attrs = append(attrs, attribute.String("mmx.daemon_instance_id", mmxDaemonIdentity.instanceID))
		}
		if mmxDaemonIdentity.cliVersion != "" {
			attrs = append(attrs, attribute.String("mmx.daemon_version", mmxDaemonIdentity.cliVersion))
		}
	}
	mmxDaemonIdentity.mu.Unlock()
	return sdkresource.NewWithAttributes("", attrs...)
}

// mmxOtelProviderState holds the lazily created tracer provider. It is only
// ever created once MULTICA_OTEL_ENDPOINT is set and a task span is needed.
var mmxOtelProviderState struct {
	once     sync.Once
	provider *sdktrace.TracerProvider
	err      error
}

func mmxOtelProvider() (*sdktrace.TracerProvider, error) {
	mmxOtelProviderState.once.Do(func() {
		endpoint := mmxOtelEndpoint()
		if endpoint == "" {
			mmxOtelProviderState.err = errors.New("otel: no endpoint configured")
			return
		}
		opts := []otlptracehttp.Option{
			otlptracehttp.WithEndpointURL(mmxNormalizeOtelEndpoint(endpoint)),
		}
		if headers := mmxOtelHeaders(); headers != nil {
			opts = append(opts, otlptracehttp.WithHeaders(headers))
		}
		exporter, err := otlptracehttp.New(context.Background(), opts...)
		if err != nil {
			mmxOtelProviderState.err = fmt.Errorf("otel: create otlp exporter: %w", err)
			return
		}
		mmxOtelProviderState.provider = sdktrace.NewTracerProvider(
			sdktrace.WithBatcher(exporter),
			sdktrace.WithResource(mmxOtelResourceMMX()),
			sdktrace.WithSampler(sdktrace.ParentBased(sdktrace.AlwaysSample())),
			sdktrace.WithIDGenerator(mmxTaskIDGenerator{}),
		)
	})
	return mmxOtelProviderState.provider, mmxOtelProviderState.err
}

// mmxDeterministicTraceID derives a stable trace id from a task id so the
// same task always lands in the same Phoenix trace across daemon restarts.
// UUID-shaped ids are used verbatim (hyphens stripped); anything else is
// hashed with SHA-256 so malformed ids still produce a valid trace.
func mmxDeterministicTraceID(taskID string) (trace.TraceID, bool) {
	if taskID == "" {
		return trace.TraceID{}, false
	}
	if hex := strings.ReplaceAll(taskID, "-", ""); len(hex) == 32 {
		if tid, err := trace.TraceIDFromHex(hex); err == nil && tid.IsValid() {
			return tid, true
		}
	}
	sum := sha256.Sum256([]byte("multica-otel-trace:" + taskID))
	var tid trace.TraceID
	copy(tid[:], sum[:16])
	if !tid.IsValid() {
		return trace.TraceID{}, false
	}
	return tid, true
}

// mmxDeterministicSpanID derives a stable span id from a task id and a salt
// byte, so the root span and its children never collide.
func mmxDeterministicSpanID(taskID string, salt byte) (trace.SpanID, bool) {
	if taskID == "" {
		return trace.SpanID{}, false
	}
	h := sha256.New()
	h.Write([]byte{salt})
	h.Write([]byte("multica-otel-span:"))
	h.Write([]byte(taskID))
	var sid trace.SpanID
	copy(sid[:], h.Sum(nil)[:8])
	if !sid.IsValid() {
		return trace.SpanID{}, false
	}
	return sid, true
}

// Child span ownership (zero-duplication contract): exactly one layer emits
// LLM/tool spans for a task.
const (
	// mmxChildSourceNative: the child runtime exports its own spans; the
	// daemon emits the root envelope only.
	mmxChildSourceNative = "native_child"
	// mmxChildSourceSynth: the child has no native OTel; the daemon
	// synthesizes tool spans from the message stream.
	mmxChildSourceSynth = "daemon_synth"
	// mmxChildSourceNone: root envelope only (e.g. dsh until its nested
	// guard ships).
	mmxChildSourceNone = "root_only"
)

// mmxOtelChildSource is the otel_child_source switch, keyed by provider.
func mmxOtelChildSource(provider string) string {
	switch provider {
	case "claude":
		return mmxChildSourceNative
	case "opencode", "antigravity", "freebuff":
		return mmxChildSourceSynth
	default:
		return mmxChildSourceNone
	}
}

// mmxOtelTokenSource names who owns token/cost attributes for the run.
// Empty for root_only runs (no token emitter configured).
func mmxOtelTokenSource(childSource string) string {
	switch childSource {
	case mmxChildSourceNative:
		return "child_native"
	case mmxChildSourceSynth:
		return "daemon_synth"
	default:
		return ""
	}
}

// mmxOtelForcesColdStartMMX reports whether the task must skip the warm pool:
// pooled processes strip volatile env, so a native-child runtime would never
// see the telemetry env. Only true when export is on.
func mmxOtelForcesColdStartMMX(provider string) bool {
	return mmxOtelEnabled() && mmxOtelChildSource(provider) == mmxChildSourceNative
}

// mmxInjectOtelEnv publishes the W3C trace context and the OTEL_* knobs the
// native-child runtime inside the task reads, so it joins the daemon's trace
// instead of forking a new one. It mutates env in place. Callers only invoke
// it for native-child providers.
func mmxInjectOtelEnv(env map[string]string, task Task, spanCtx trace.SpanContext) {
	env["TRACEPARENT"] = fmt.Sprintf("00-%s-%s-%02x", spanCtx.TraceID(), spanCtx.SpanID(), byte(spanCtx.TraceFlags()))
	env["OTEL_EXPORTER_OTLP_PROTOCOL"] = "http/protobuf"
	env["OTEL_EXPORTER_OTLP_TRACES_ENDPOINT"] = mmxNormalizeOtelEndpoint(mmxOtelEndpoint())
	res := []string{
		"service.name=multica-agent",
		"openinference.project.name=" + mmxOtelProjectName,
		"mmx.task_id=" + task.ID,
	}
	if task.IssueID != "" {
		res = append(res, "mmx.issue_id="+task.IssueID)
	}
	if task.AgentID != "" {
		res = append(res, "mmx.agent_id="+task.AgentID)
	}
	env["OTEL_RESOURCE_ATTRIBUTES"] = strings.Join(res, ",")
	env["OTEL_TRACES_EXPORTER"] = "otlp"
	env["OTEL_METRICS_EXPORTER"] = "none"
	env["OTEL_LOGS_EXPORTER"] = "none"
	env["CLAUDE_CODE_ENABLE_TELEMETRY"] = "1"
	env["CLAUDE_CODE_ENHANCED_TELEMETRY_BETA"] = "1"
}

type mmxTaskIDKey struct{}

// mmxTaskIDGenerator makes the root span's ids deterministic per task so the
// root is a true root (no remote parent). Only spans started on a context
// carrying a task id are affected; children (which have a valid parent) use
// NewSpanID and get random ids.
type mmxTaskIDGenerator struct{}

func (mmxTaskIDGenerator) NewIDs(ctx context.Context) (trace.TraceID, trace.SpanID) {
	if taskID, _ := ctx.Value(mmxTaskIDKey{}).(string); taskID != "" {
		if tid, ok := mmxDeterministicTraceID(taskID); ok {
			if sid, ok := mmxDeterministicSpanID(taskID, 0); ok {
				return tid, sid
			}
		}
	}
	tid, sid := randomIDs()
	return tid, sid
}

func (mmxTaskIDGenerator) NewSpanID(ctx context.Context, traceID trace.TraceID) trace.SpanID {
	_, sid := randomIDs()
	return sid
}

func randomIDs() (trace.TraceID, trace.SpanID) {
	var tid trace.TraceID
	var sid trace.SpanID
	_, _ = rand.Read(tid[:])
	_, _ = rand.Read(sid[:])
	return tid, sid
}

// mmxOtelTaskRegistry maps live task ids to their open task spans. The
// registry mutex is always taken before any entry mutex (never the reverse).
var mmxOtelTaskRegistry struct {
	mu   sync.Mutex
	byID map[string]*mmxOtelTaskSpan
}

// mmxOtelNoopFinish is the static no-op returned whenever tracing is
// disabled; handing it back allocates nothing.
var mmxOtelNoopFinish = func(*TaskResult, *error) {}

type mmxOtelTaskSpan struct {
	mu          sync.Mutex
	childSource string
	taskID      string
	ctx         context.Context
	span        trace.Span
	tracer      trace.Tracer
	tools       map[string]*mmxOtelToolSpan
	closed      bool
}

type mmxOtelToolSpan struct {
	span   trace.Span
	closed bool
}

// mmxBeginTaskSpanMMX is the test seam: tests swap it for a tracer backed by
// an in-memory recorder. The default path starts the root "agent task" span
// under a deterministic remote parent so every run of a task shares one trace.
var mmxBeginTaskSpanMMX = mmxDefaultBeginTaskSpanMMX

func mmxDefaultBeginTaskSpanMMX(ctx context.Context, task Task, provider string, warmPool bool) (context.Context, trace.Span, trace.Tracer, error) {
	tp, err := mmxOtelProvider()
	if err != nil {
		return ctx, nil, nil, err
	}
	return mmxStartRootSpanMMX(tp, ctx, task)
}

// mmxStartRootSpanMMX starts the root mmx.agent_run span with deterministic
// trace/span ids (via mmxTaskIDGenerator on tp) and NO remote parent, so it
// exports as a true root. tp must be built with mmxTaskIDGenerator.
func mmxStartRootSpanMMX(tp *sdktrace.TracerProvider, ctx context.Context, task Task) (context.Context, trace.Span, trace.Tracer, error) {
	if _, ok := mmxDeterministicTraceID(task.ID); !ok {
		return ctx, nil, nil, fmt.Errorf("otel: cannot derive trace id from task id %q", task.ID)
	}
	tracer := tp.Tracer(mmxOtelTracerScopeName)
	ctx, span := tracer.Start(context.WithValue(ctx, mmxTaskIDKey{}, task.ID), mmxOtelTaskSpanName, trace.WithNewRoot())
	return ctx, span, tracer, nil
}

// startOtelTaskMMX opens the per-task span and returns the finish closure
// runTask defers. When tracing is disabled it returns the shared static
// no-op, so the hot path costs one env lookup and one func return.
func (d *Daemon) startOtelTaskMMX(ctx context.Context, task Task, provider string, warmPool bool, agentEnv map[string]string) func(*TaskResult, *error) {
	if !mmxOtelEnabled() {
		return mmxOtelNoopFinish
	}
	spanCtx, span, tracer, err := mmxBeginTaskSpanMMX(ctx, task, provider, warmPool)
	if err != nil || span == nil {
		return mmxOtelNoopFinish
	}
	childSource := mmxOtelChildSource(provider)
	span.SetAttributes(
		attribute.String("task.id", task.ID),
		attribute.String("mmx.task_id", task.ID),
		attribute.String("task.provider", provider),
		attribute.Bool("warm_pool.enabled", warmPool),
		attribute.String("mmx.otel_child_source", childSource),
	)
	if tokSource := mmxOtelTokenSource(childSource); tokSource != "" {
		span.SetAttributes(attribute.String("mmx.token_source", tokSource))
	}
	if task.AgentID != "" {
		span.SetAttributes(attribute.String("task.agent_id", task.AgentID))
	}
	if task.IssueID != "" {
		span.SetAttributes(attribute.String("issue.id", task.IssueID), attribute.String("mmx.issue_id", task.IssueID))
	}
	if agentEnv != nil && childSource == mmxChildSourceNative {
		mmxInjectOtelEnv(agentEnv, task, span.SpanContext())
	}
	entry := &mmxOtelTaskSpan{
		childSource: childSource,
		taskID:      task.ID,
		ctx:         spanCtx,
		span:        span,
		tracer:      tracer,
		tools:       map[string]*mmxOtelToolSpan{},
	}
	mmxOtelTaskRegistry.mu.Lock()
	if mmxOtelTaskRegistry.byID == nil {
		mmxOtelTaskRegistry.byID = map[string]*mmxOtelTaskSpan{}
	}
	if old, ok := mmxOtelTaskRegistry.byID[task.ID]; ok && old != entry {
		old.mmxCloseSupersededLocked()
	}
	mmxOtelTaskRegistry.byID[task.ID] = entry
	mmxOtelTaskRegistry.mu.Unlock()
	return entry.mmxFinish
}

// observeOtelMessageMMX mirrors tool-use/tool-result messages into child
// spans. It is a pure observer: it never blocks the drain loop and silently
// drops messages for tasks it does not know.
func (d *Daemon) observeOtelMessageMMX(taskID string, msg agent.Message) {
	if !mmxOtelEnabled() {
		return
	}
	mmxOtelTaskRegistry.mu.Lock()
	entry := mmxOtelTaskRegistry.byID[taskID]
	mmxOtelTaskRegistry.mu.Unlock()
	if entry == nil {
		return
	}
	entry.mmxObserve(msg)
}

func (e *mmxOtelTaskSpan) mmxObserve(msg agent.Message) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.closed || e.childSource != mmxChildSourceSynth {
		// native_child / root_only: the daemon never emits tool spans.
		return
	}
	switch msg.Type {
	case agent.MessageToolUse:
		if msg.CallID == "" {
			return
		}
		if _, dup := e.tools[msg.CallID]; dup {
			return
		}
		name := msg.Tool
		if name == "" {
			name = "tool"
		}
		_, span := e.tracer.Start(e.ctx, name)
		span.SetAttributes(
			attribute.String("tool.name", msg.Tool),
			attribute.String("tool.call_id", msg.CallID),
		)
		e.tools[msg.CallID] = &mmxOtelToolSpan{span: span}
	case agent.MessageToolResult:
		tool, ok := e.tools[msg.CallID]
		if !ok || tool.closed {
			return
		}
		// Backends do not consistently set Status on tool results, so fall
		// back to the message-level error fields.
		if msg.Status == "error" || msg.Level == "error" {
			tool.span.SetStatus(codes.Error, "tool call failed")
		} else {
			tool.span.SetStatus(codes.Ok, "")
		}
		tool.span.End()
		tool.closed = true
		delete(e.tools, msg.CallID)
	}
}

// mmxFinish closes the task span once and records the task outcome. It is
// safe to call after the entry was superseded or already closed.
func (e *mmxOtelTaskSpan) mmxFinish(res *TaskResult, retErr *error) {
	mmxOtelTaskRegistry.mu.Lock()
	if cur, ok := mmxOtelTaskRegistry.byID[e.taskID]; ok && cur == e {
		delete(mmxOtelTaskRegistry.byID, e.taskID)
	}
	mmxOtelTaskRegistry.mu.Unlock()

	e.mu.Lock()
	defer e.mu.Unlock()
	if e.closed {
		return
	}
	e.closed = true

	e.mmxCloseUnclosedToolsLocked()

	if res != nil {
		attrs := make([]attribute.KeyValue, 0, 4)
		if res.Status != "" {
			attrs = append(attrs, attribute.String("task.status", res.Status))
		}
		if res.SessionID != "" {
			attrs = append(attrs, attribute.String("task.session_id", res.SessionID))
		}
		if res.Model != "" {
			attrs = append(attrs, attribute.String("task.model", res.Model))
		}
		if res.FailureReason != "" {
			attrs = append(attrs, attribute.String("task.failure_reason", res.FailureReason))
		}
		if len(attrs) > 0 {
			e.span.SetAttributes(attrs...)
		}
		for _, usage := range res.Usage {
			evAttrs := []attribute.KeyValue{
				attribute.String("usage.provider", usage.Provider),
				attribute.String("usage.model", usage.Model),
				attribute.Int64("usage.input_tokens", usage.InputTokens),
				attribute.Int64("usage.output_tokens", usage.OutputTokens),
				attribute.Int64("usage.cache_read_tokens", usage.CacheReadTokens),
				attribute.Int64("usage.cache_write_tokens", usage.CacheWriteTokens),
				attribute.Int64("usage.cost_usd_ticks", usage.CostUSDTicks),
			}
			if usage.QuotaRefused {
				evAttrs = append(evAttrs, attribute.Bool("usage.quota_refused", true))
			}
			e.span.AddEvent("usage", trace.WithAttributes(evAttrs...))
		}
	}

	switch {
	case retErr != nil && *retErr != nil:
		e.span.RecordError(*retErr)
		e.span.SetStatus(codes.Error, (*retErr).Error())
	case res != nil && res.Status != "" && res.Status != "completed":
		e.span.SetStatus(codes.Error, "task status: "+res.Status)
	case res != nil:
		e.span.SetStatus(codes.Ok, "")
	}
	// res == nil with no error (daemon shutdown close): leave status unset.
	e.span.End()
}

// mmxCloseSupersededLocked ends a task span that a re-registration replaced.
// The registry mutex must be held by the caller.
func (e *mmxOtelTaskSpan) mmxCloseSupersededLocked() {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.closed {
		return
	}
	e.closed = true
	e.mmxCloseUnclosedToolsLocked()
	e.span.AddEvent("task.superseded")
	e.span.SetStatus(codes.Error, "task superseded by re-registration")
	e.span.End()
}

// mmxCloseUnclosedToolsLocked ends any tool spans whose result never
// arrived. The entry mutex must be held by the caller.
func (e *mmxOtelTaskSpan) mmxCloseUnclosedToolsLocked() {
	for callID, tool := range e.tools {
		if !tool.closed {
			tool.span.SetStatus(codes.Error, "tool call never returned")
			tool.span.End()
			tool.closed = true
		}
		delete(e.tools, callID)
	}
}

// shutdownOtelMMX closes any still-open task spans and flushes the provider
// on daemon shutdown. Flush is best-effort: the exporter retries on its own,
// and a failing collector must never block daemon exit. Disabled daemons
// return immediately.
func (d *Daemon) shutdownOtelMMX() {
	if !mmxOtelEnabled() {
		return
	}
	mmxOtelTaskRegistry.mu.Lock()
	entries := make([]*mmxOtelTaskSpan, 0, len(mmxOtelTaskRegistry.byID))
	for _, entry := range mmxOtelTaskRegistry.byID {
		entries = append(entries, entry)
	}
	mmxOtelTaskRegistry.byID = map[string]*mmxOtelTaskSpan{}
	mmxOtelTaskRegistry.mu.Unlock()
	for _, entry := range entries {
		entry.mmxFinish(nil, nil)
	}
	provider, err := mmxOtelProvider()
	if err != nil || provider == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), mmxOtelShutdownBudget)
	defer cancel()
	_ = provider.ForceFlush(ctx)
	_ = provider.Shutdown(ctx)
}
