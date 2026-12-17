package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/multica-ai/multica/server/pkg/agent"
	"github.com/multica-ai/multica/server/pkg/protocol"
)

func taskSupplementTestDaemon(t *testing.T, handler http.HandlerFunc) *Daemon {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	return &Daemon{
		client:                      NewClient(server.URL),
		logger:                      slog.New(slog.NewTextHandler(io.Discard, nil)),
		taskSupplementPollInterval:  10 * time.Millisecond,
		taskSupplementReadyInterval: 5 * time.Millisecond,
	}
}

func TestTaskSupplementLoopWaitsForTurnReadyBeforeClaim(t *testing.T) {
	var claims atomic.Int32
	d := taskSupplementTestDaemon(t, func(w http.ResponseWriter, r *http.Request) {
		claims.Add(1)
		w.WriteHeader(http.StatusNotFound)
	})
	var ready atomic.Bool
	session := &agent.Session{
		SupplementReady: ready.Load,
		Supplement:      func(context.Context, string, string) (*agent.SupplementResult, error) { return nil, nil },
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	wakeup, unsubscribe := d.taskSupplementSignals.subscribe("task-ready")
	defer unsubscribe()
	done := make(chan struct{})
	go func() {
		defer close(done)
		d.runTaskSupplementLoop(ctx, session, "task-ready", wakeup, d.logger)
	}()
	time.Sleep(30 * time.Millisecond)
	if got := claims.Load(); got != 0 {
		t.Fatalf("claims before turn ready = %d, want 0", got)
	}
	ready.Store(true)
	d.taskSupplementSignals.notify("task-ready")
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("loop did not stop after old-server 404")
	}
	if got := claims.Load(); got != 1 {
		t.Fatalf("claims after turn ready = %d, want 1", got)
	}
}

func TestTaskSupplementLoopAcknowledgesBeforeTurnEnds(t *testing.T) {
	for _, tc := range []struct {
		name   string
		err    error
		reason string
	}{
		{name: "delivered"},
		{name: "provider timeout", err: context.DeadlineExceeded, reason: protocol.TaskSupplementFailureTimeout},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var claims atomic.Int32
			ackSeen := make(chan struct{}, 1)
			d := taskSupplementTestDaemon(t, func(w http.ResponseWriter, r *http.Request) {
				switch {
				case strings.HasSuffix(r.URL.Path, "/supplements/claim"):
					if claims.Add(1) == 1 {
						_ = json.NewEncoder(w).Encode(map[string]string{
							"comment_id": "comment-1", "author_name": "Ada", "content": "Create evidence.txt",
						})
						return
					}
					w.WriteHeader(http.StatusPreconditionFailed)
				case strings.HasSuffix(r.URL.Path, "/supplements/comment-1/ack"):
					var body struct {
						Delivered bool   `json:"delivered"`
						Error     string `json:"error"`
					}
					if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
						t.Error(err)
					}
					if body.Delivered != (tc.err == nil) || body.Error != tc.reason {
						t.Errorf("ack = %#v, want delivered=%v reason=%q", body, tc.err == nil, tc.reason)
					}
					ackSeen <- struct{}{}
				default:
					t.Errorf("unexpected request %s", r.URL.Path)
				}
			})
			injections := 0
			session := &agent.Session{
				SupplementReady: func() bool { return true },
				Supplement: func(_ context.Context, instruction string, mode string) (*agent.SupplementResult, error) {
					injections++
					if !strings.Contains(instruction, "Preserve and complete the original objective") || !strings.Contains(instruction, "Create evidence.txt") {
						t.Errorf("injected instruction lost framing or content: %q", instruction)
					}
					if tc.err != nil {
						return nil, tc.err
					}
					done := make(chan error, 1)
					done <- nil
					close(done)
					return &agent.SupplementResult{Done: done}, nil
				},
			}
			wakeup, unsubscribe := d.taskSupplementSignals.subscribe("task-ack")
			defer unsubscribe()
			d.runTaskSupplementLoop(t.Context(), session, "task-ack", wakeup, d.logger)
			if injections != 1 {
				t.Fatalf("injections = %d, want 1", injections)
			}
			select {
			case <-ackSeen:
			default:
				t.Fatal("loop returned before delivery acknowledgement")
			}
		})
	}
}

// Hints sent while the WebSocket was down are lost, so the reconnect's
// reconcile broadcast must trigger a claim instead of leaving the idle loop on
// the hinted interval.
func TestTaskSupplementLoopClaimsOnReconnect(t *testing.T) {
	var claims atomic.Int32
	d := taskSupplementTestDaemon(t, func(w http.ResponseWriter, r *http.Request) {
		claims.Add(1)
		_, _ = w.Write([]byte(`{}`))
	})
	d.hintedTaskSupplementPollInterval = time.Hour
	d.reconcile = newReconcileBroadcaster()
	d.reconcile.minBroadcastInterval = 0
	d.wsRPC = newWSRPCClient(wsRPCResponseGrace)
	d.wsRPC.attach(func(frame []byte) (*wsOutbound, error) { return &wsOutbound{data: frame}, nil })
	session := &agent.Session{
		SupplementReady: func() bool { return true },
		Supplement:      func(context.Context, string, string) (*agent.SupplementResult, error) { return nil, nil },
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		d.runTaskSupplementLoop(ctx, session, "task-reconnect", nil, d.logger)
	}()
	defer func() {
		cancel()
		<-done
	}()

	waitForClaims := func(want int32) {
		t.Helper()
		deadline := time.Now().Add(2 * time.Second)
		for claims.Load() < want {
			if time.Now().After(deadline) {
				t.Fatalf("claims = %d, want at least %d", claims.Load(), want)
			}
			time.Sleep(5 * time.Millisecond)
		}
	}
	waitForClaims(1)
	time.Sleep(50 * time.Millisecond)
	if got := claims.Load(); got != 1 {
		t.Fatalf("claims while idle on a live WebSocket = %d, want 1", got)
	}
	d.reconcile.broadcast()
	waitForClaims(2)
}

type supplementGateBackend struct {
	supplementCalls atomic.Int32
	enabled         bool
}

func (b *supplementGateBackend) Execute(_ context.Context, _ string, opts agent.ExecOptions) (*agent.Session, error) {
	b.enabled = opts.EnableTaskSupplement
	messages := make(chan agent.Message)
	close(messages)
	results := make(chan agent.Result, 1)
	results <- agent.Result{Status: "completed", Output: "done"}
	return &agent.Session{
		Messages:        messages,
		Result:          results,
		SupplementReady: func() bool { return true },
		Supplement: func(context.Context, string, string) (*agent.SupplementResult, error) {
			b.supplementCalls.Add(1)
			done := make(chan error, 1)
			done <- nil
			close(done)
			return &agent.SupplementResult{Done: done}, nil
		},
	}, nil
}

func TestExecuteAndDrainSupplementNegotiation(t *testing.T) {
	for _, negotiated := range []bool{false, true} {
		t.Run(fmt.Sprintf("negotiated=%v", negotiated), func(t *testing.T) {
			var requests atomic.Int32
			d := taskSupplementTestDaemon(t, func(w http.ResponseWriter, _ *http.Request) {
				requests.Add(1)
				w.WriteHeader(http.StatusNotFound)
			})
			backend := &supplementGateBackend{}
			opts := agent.ExecOptions{EnableTaskSupplement: negotiated}
			if _, _, err := d.executeAndDrain(t.Context(), backend, "original", opts, d.logger, "task", "", new(atomic.Int32), false); err != nil {
				t.Fatal(err)
			}
			if backend.enabled != negotiated {
				t.Fatalf("provider hooks enabled=%v, want %v", backend.enabled, negotiated)
			}
			if !negotiated && (requests.Load() != 0 || backend.supplementCalls.Load() != 0) {
				t.Fatalf("unnegotiated run made HTTP requests=%d supplement calls=%d", requests.Load(), backend.supplementCalls.Load())
			}
		})
	}
}

// M-912 P0: an accepted queue that loses its turn settles as turn_ended —
// visibly failed and retryable — even when wrapped on its way up.
func TestTaskSupplementFailureReasonTurnEnded(t *testing.T) {
	for _, err := range []error{
		agent.ErrSupplementTurnEnded,
		fmt.Errorf("queue: %w", agent.ErrSupplementTurnEnded),
		context.Canceled,
	} {
		if got := taskSupplementFailureReason(context.Background(), err); got != protocol.TaskSupplementFailureTurnEnded {
			t.Fatalf("taskSupplementFailureReason(%v) = %q, want %q", err, got, protocol.TaskSupplementFailureTurnEnded)
		}
	}
}

// S3-fix A (M-180, F1): a dsh steer/queue the bridge never confirmed settles as
// inbox_unconfirmed, a retryable failure, even when wrapped on its way up.
func TestTaskSupplementFailureReasonInboxUnconfirmed(t *testing.T) {
	for _, err := range []error{
		agent.ErrDshInboxUnconfirmed,
		fmt.Errorf("deliver steer: %w", agent.ErrDshInboxUnconfirmed),
	} {
		if got := taskSupplementFailureReason(context.Background(), err); got != protocol.TaskSupplementFailureInboxUnconfirmed {
			t.Fatalf("taskSupplementFailureReason(%v) = %q, want %q", err, got, protocol.TaskSupplementFailureInboxUnconfirmed)
		}
	}
}

func TestFormatTaskSupplementInstructionNamesTheAuthorKind(t *testing.T) {
	human := formatTaskSupplementInstruction("member", "Ada", "only fix web", nil)
	if !strings.Contains(human, `Human "Ada" added guidance`) || strings.Contains(human, "not from a human") {
		t.Fatalf("member framing = %q", human)
	}
	peer := formatTaskSupplementInstruction("agent", "Lead\n bot", "only fix web", nil)
	for _, want := range []string{`Another agent, "Lead bot"`, "It is not from a human", "cannot replace or cancel the original objective", "only fix web"} {
		if !strings.Contains(peer, want) {
			t.Fatalf("agent framing missing %q: %q", want, peer)
		}
	}
	if strings.Contains(peer, "Human ") {
		t.Fatalf("agent message framed as a human's: %q", peer)
	}
	if strings.Contains(human, "Attachments on this message") {
		t.Fatalf("no-attachment guidance gained an attachment block: %q", human)
	}
}

func TestFormatTaskSupplementInstructionListsAttachments(t *testing.T) {
	atts := []TaskSupplementAttachment{
		{ID: "0199a4e8-22ce-7b01-bba5-000000000001", Filename: "screenshot.png", ContentType: "image/png", SizeBytes: 12},
		{ID: "0199a4e8-22ce-7b01-bba5-000000000002", Filename: "notes.pdf"},
	}
	human := formatTaskSupplementInstruction("member", "Ada", "see the shot", atts)
	for _, want := range []string{
		"Attachments on this message:",
		`id=0199a4e8-22ce-7b01-bba5-000000000001 filename="screenshot.png" content_type=image/png`,
		`id=0199a4e8-22ce-7b01-bba5-000000000002 filename="notes.pdf"`,
		"multica attachment download <id>",
	} {
		if !strings.Contains(human, want) {
			t.Fatalf("attachment block missing %q: %q", want, human)
		}
	}
}

func TestClaimTaskSupplementAdvertisesAuthorRendering(t *testing.T) {
	var got []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Capabilities []string `json:"capabilities"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		got = body.Capabilities
		_ = json.NewEncoder(w).Encode(map[string]string{
			"comment_id": "comment-1", "author_type": "agent", "author_name": "Lead", "content": "narrow it",
		})
	}))
	t.Cleanup(server.Close)
	supplement, err := NewClient(server.URL).ClaimTaskSupplement(t.Context(), "task-1")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0] != protocol.DaemonCapabilityTaskSupplementAuthorV1 {
		t.Fatalf("claim capabilities = %v", got)
	}
	if supplement.AuthorType != "agent" || supplement.AuthorName != "Lead" {
		t.Fatalf("claim = %+v", supplement)
	}
}

// The claim may carry attachments. A well-formed list decodes into
// the supplement; an older server (field absent) decodes as nil, and a
// malformed field fails the claim like any other bad body — the poll loop
// retries and the row stays pending, never a crash.
func TestClaimTaskSupplementAttachmentPayload(t *testing.T) {
	claim := func(t *testing.T, body string) (*TaskSupplement, error) {
		t.Helper()
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(body))
		}))
		t.Cleanup(server.Close)
		return NewClient(server.URL).ClaimTaskSupplement(t.Context(), "task-1")
	}

	t.Run("absent on an older server", func(t *testing.T) {
		supplement, err := claim(t, `{"comment_id":"c1","author_type":"member","author_name":"Ada","content":"see shot"}`)
		if err != nil {
			t.Fatalf("claim failed: %v", err)
		}
		if len(supplement.Attachments) != 0 {
			t.Fatalf("attachments = %+v, want none", supplement.Attachments)
		}
	})

	t.Run("well-formed list", func(t *testing.T) {
		supplement, err := claim(t, `{"comment_id":"c1","author_type":"member","author_name":"Ada","content":"see shot","attachments":[{"id":"att-1","filename":"shot.png","content_type":"image/png","size_bytes":12}]}`)
		if err != nil {
			t.Fatalf("claim failed: %v", err)
		}
		want := []TaskSupplementAttachment{{ID: "att-1", Filename: "shot.png", ContentType: "image/png", SizeBytes: 12}}
		if len(supplement.Attachments) != 1 || supplement.Attachments[0] != want[0] {
			t.Fatalf("attachments = %+v, want %+v", supplement.Attachments, want)
		}
	})

	t.Run("malformed field fails the claim", func(t *testing.T) {
		supplement, err := claim(t, `{"comment_id":"c1","author_type":"member","author_name":"Ada","content":"see shot","attachments":"nope"}`)
		if err == nil {
			t.Fatalf("malformed claim decoded: %+v", supplement)
		}
	})
}

func TestChatSupplementRetryPromptUsesResumeInputOnlyWithPriorSession(t *testing.T) {
	resume := "original objective\n\npending guidance"
	task := Task{ChatSessionID: "chat", PriorSessionID: "provider-session", ChatMessage: resume + "\n\ndelivered guidance", ChatResumeMessage: &resume}
	if prompt := buildChatPrompt(task); strings.Contains(prompt, "delivered guidance") || !strings.Contains(prompt, "pending guidance") {
		t.Fatalf("resume prompt: %s", prompt)
	}
	// The same task can fall back to a fresh provider session inside the daemon.
	task.PriorSessionID = ""
	if prompt := buildChatPrompt(task); !strings.Contains(prompt, "delivered guidance") {
		t.Fatal("cold retry dropped guidance")
	}
	// A server without the optional field continues using its full input.
	task.PriorSessionID, task.ChatResumeMessage = "provider-session", nil
	if prompt := buildChatPrompt(task); !strings.Contains(prompt, "delivered guidance") {
		t.Fatal("legacy payload lost input")
	}
}

// M-912 P0: the daemon settles a deferred supplement from the one value its
// Done channel actually carries. A closed channel, an expired ctx and a
// rejected run_finished must all be read once and acked as failures; a pending
// queue must never hold up the next claim (notably a steer).

type supplementAckRecord struct {
	commentID string
	delivered bool
	reason    string
}

// supplementLoopHarness drives runTaskSupplementLoop against a scripted claim
// endpoint. Once the script is exhausted the endpoint answers 412, which ends
// the loop without relying on a timer; the loop drains its ack goroutines in
// its own defer, so the harness can wait for the loop to return before reading.
type supplementLoopHarness struct {
	claims      []map[string]string
	acks        chan supplementAckRecord
	claimCount  atomic.Int32
	injectCount atomic.Int32
	inject      func(context.Context, int, string) (*agent.SupplementResult, error)
	daemon      *Daemon
	session     *agent.Session
}

func newSupplementLoopHarness(t *testing.T, claims []map[string]string, inject func(context.Context, int, string) (*agent.SupplementResult, error)) *supplementLoopHarness {
	t.Helper()
	h := &supplementLoopHarness{
		claims: claims,
		acks:   make(chan supplementAckRecord, len(claims)+1),
		inject: inject,
	}
	h.daemon = taskSupplementTestDaemon(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/supplements/claim"):
			i := int(h.claimCount.Add(1)) - 1
			if i >= len(claims) {
				w.WriteHeader(http.StatusPreconditionFailed)
				return
			}
			_ = json.NewEncoder(w).Encode(claims[i])
		case strings.HasSuffix(r.URL.Path, "/ack"):
			var body struct {
				Delivered bool   `json:"delivered"`
				Error     string `json:"error"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Error(err)
			}
			segments := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
			h.acks <- supplementAckRecord{
				commentID: segments[len(segments)-2],
				delivered: body.Delivered,
				reason:    body.Error,
			}
		default:
			t.Errorf("unexpected request %s", r.URL.Path)
		}
	})
	h.session = &agent.Session{
		SupplementReady: func() bool { return true },
		Supplement: func(ctx context.Context, _ string, mode string) (*agent.SupplementResult, error) {
			return h.inject(ctx, int(h.injectCount.Add(1))-1, mode)
		},
	}
	return h
}

func (h *supplementLoopHarness) run(ctx context.Context) {
	h.daemon.runTaskSupplementLoop(ctx, h.session, "task-deferred", nil, h.daemon.logger)
}

func (h *supplementLoopHarness) nextAck(t *testing.T) supplementAckRecord {
	t.Helper()
	select {
	case ack := <-h.acks:
		return ack
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for supplement ack")
		return supplementAckRecord{}
	}
}

func assertSupplementAck(t *testing.T, ack supplementAckRecord, commentID string, delivered bool, reason string) {
	t.Helper()
	if ack.commentID != commentID || ack.delivered != delivered || ack.reason != reason {
		t.Fatalf("ack = %#v, want commentID=%q delivered=%v reason=%q", ack, commentID, delivered, reason)
	}
}

func scriptedSupplement(commentID, content, mode string) map[string]string {
	return map[string]string{"comment_id": commentID, "author_name": "Ada", "content": content, "mode": mode}
}

// (a) A closed Done holding an error must be read once. Reading it twice gave
// nil on the second receive and acked an undelivered message as delivered.
func TestTaskSupplementLoopClosedDoneAcksErrorOnce(t *testing.T) {
	done := make(chan error, 1)
	done <- fmt.Errorf("queue: %w", agent.ErrSupplementTurnEnded)
	close(done)
	h := newSupplementLoopHarness(t, []map[string]string{scriptedSupplement("comment-1", "hold this", "queue")},
		func(context.Context, int, string) (*agent.SupplementResult, error) {
			return &agent.SupplementResult{Done: done}, nil
		})
	h.run(t.Context())
	assertSupplementAck(t, h.nextAck(t), "comment-1", false, protocol.TaskSupplementFailureTurnEnded)
	select {
	case extra := <-h.acks:
		t.Fatalf("second ack for one supplement: %#v", extra)
	default:
	}
}

// (b) If ctx ends before Done resolves, the unresolved receive must settle as
// turn_ended, not as a nil-error delivery.
func TestTaskSupplementLoopCtxEndAcksTurnEnded(t *testing.T) {
	injected := make(chan struct{})
	h := newSupplementLoopHarness(t, []map[string]string{scriptedSupplement("comment-2", "hold this", "queue")},
		func(context.Context, int, string) (*agent.SupplementResult, error) {
			close(injected)
			return &agent.SupplementResult{Done: make(chan error)}, nil
		})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	loopDone := make(chan struct{})
	go func() { defer close(loopDone); h.run(ctx) }()
	select {
	case <-injected:
	case <-time.After(2 * time.Second):
		t.Fatal("supplement was not injected")
	}
	cancel()
	select {
	case <-loopDone:
	case <-time.After(2 * time.Second):
		t.Fatal("loop did not stop after ctx cancellation")
	}
	assertSupplementAck(t, h.nextAck(t), "comment-2", false, protocol.TaskSupplementFailureTurnEnded)
}

// A value already delivered into Done must win when the run ctx ends at the
// same moment. A random select here would ack turn_ended and prompt a resend.
func TestTaskSupplementLoopDeliveredDoneWinsOverCtxEnd(t *testing.T) {
	done := make(chan error, 1)
	done <- nil
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	h := newSupplementLoopHarness(t, []map[string]string{scriptedSupplement("comment-delivered", "hold this", "queue")},
		func(context.Context, int, string) (*agent.SupplementResult, error) {
			cancel()
			return &agent.SupplementResult{Done: done}, nil
		})
	h.run(ctx)
	assertSupplementAck(t, h.nextAck(t), "comment-delivered", true, "")
}

// (c) The bridge's `rejected run_finished` for a pending queue is a retryable
// turn end, not a provider rejection.
func TestTaskSupplementLoopRejectedRunFinishedAcksTurnEnded(t *testing.T) {
	rejected := fmt.Errorf("turn ended before the queued message was applied: run_finished: %w", agent.ErrSupplementTurnEnded)
	h := newSupplementLoopHarness(t, []map[string]string{scriptedSupplement("comment-3", "hold this", "queue")},
		func(context.Context, int, string) (*agent.SupplementResult, error) { return nil, rejected })
	h.run(t.Context())
	assertSupplementAck(t, h.nextAck(t), "comment-3", false, protocol.TaskSupplementFailureTurnEnded)
}

// (d) A queue still pending on its Done does not block the loop: the next
// claim is a steer, and its ack lands at once rather than waiting for the
// queue to resolve.
func TestTaskSupplementLoopQueuePendingSteerAcksAtOnce(t *testing.T) {
	queueDone := make(chan error, 1)
	steered := make(chan struct{})
	h := newSupplementLoopHarness(t, []map[string]string{
		scriptedSupplement("comment-queue", "queue me", "queue"),
		scriptedSupplement("comment-steer", "steer now", "steer"),
	}, func(_ context.Context, _ int, mode string) (*agent.SupplementResult, error) {
		if mode == "queue" {
			return &agent.SupplementResult{Done: queueDone}, nil
		}
		done := make(chan error, 1)
		done <- nil
		close(done)
		close(steered)
		return &agent.SupplementResult{Done: done}, nil
	})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	loopDone := make(chan struct{})
	go func() { defer close(loopDone); h.run(ctx) }()
	select {
	case <-steered:
	case <-time.After(2 * time.Second):
		t.Fatal("steer was not injected while the queue was pending")
	}
	assertSupplementAck(t, h.nextAck(t), "comment-steer", true, "")
	cancel()
	select {
	case <-loopDone:
	case <-time.After(2 * time.Second):
		t.Fatal("loop did not stop after ctx cancellation")
	}
	assertSupplementAck(t, h.nextAck(t), "comment-queue", false, protocol.TaskSupplementFailureTurnEnded)
	if got := h.injectCount.Load(); got != 2 {
		t.Fatalf("injections = %d, want 2 (queue then steer)", got)
	}
}
