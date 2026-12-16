package agent

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"runtime"
	"strings"
	"testing"
	"time"
)

// M-912 P0: a queue supplement counts as delivered only once the bridge
// reports `applied`. `accepted` merely holds the message for the next turn,
// so a turn that ends first must fail the supplement visibly
// (ErrSupplementTurnEnded, settled as turn_ended by the daemon) instead of
// dropping it silently. Steer behavior is unchanged: `accepted` delivers.
func TestDshQueueWaitsForApplied(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell fixture")
	}
	for _, tc := range []struct {
		name string
		// answers are the inbox_state lines the bridge prints after reading
		// the supplement command, in order.
		answers []string
		mode    string
		// wantTurnEnded expects the supplement to fail because the turn ended
		// before the queued message was applied.
		wantTurnEnded bool
	}{
		{
			name: "queue accepted then applied is delivered",
			answers: []string{
				`{"v":1,"type":"inbox_state","request_id":"task-q","command":"queue","state":"accepted"}`,
				`{"v":1,"type":"inbox_state","request_id":"task-q","command":"queue","state":"applied"}`,
			},
			mode: "queue",
		},
		{
			name: "queue applied without a separate accept is delivered",
			answers: []string{
				`{"v":1,"type":"inbox_state","request_id":"task-q","command":"queue","state":"applied"}`,
			},
			mode: "queue",
		},
		{
			name: "queue accepted then turn ends fails visibly",
			answers: []string{
				`{"v":1,"type":"inbox_state","request_id":"task-q","command":"queue","state":"accepted"}`,
			},
			mode:          "queue",
			wantTurnEnded: true,
		},
		{
			name: "steer accepted then turn ends is still delivered",
			answers: []string{
				`{"v":1,"type":"inbox_state","request_id":"task-q","command":"steer","state":"accepted"}`,
			},
			mode: "steer",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var script strings.Builder
			fmt.Fprintf(&script, "printf '%%s\\n' '{\"v\":1,\"type\":\"ready\",\"runtime\":\"dsh\",\"plugin_version\":\"test\",\"capabilities\":{\"steer\":true,\"queue\":true}}'\n")
			fmt.Fprintf(&script, "IFS= read -r execute\n")
			fmt.Fprintf(&script, "printf '%%s\\n' '{\"v\":1,\"type\":\"session\",\"request_id\":\"task-q\",\"session_id\":\"session-q\",\"resumed\":false}'\n")
			fmt.Fprintf(&script, "IFS= read -r cmd\n")
			fmt.Fprintf(&script, "printf '%%s\\n' \"$cmd\" | grep -q '\"type\":\"%s\"' || exit 7\n", tc.mode)
			for _, answer := range tc.answers {
				fmt.Fprintf(&script, "printf '%%s\\n' '%s'\n", answer)
			}
			fmt.Fprintf(&script, "printf '%%s\\n' '{\"v\":1,\"type\":\"result\",\"request_id\":\"task-q\",\"status\":\"completed\",\"session_id\":\"session-q\",\"output\":\"done\",\"resume_rejected\":false}'\n")
			bin := writeDshFixture(t, script.String())
			b, err := New("dsh", Config{ExecutablePath: bin, TaskID: "task-q", Logger: slog.Default()})
			if err != nil {
				t.Fatal(err)
			}
			session, err := b.Execute(context.Background(), "hello", ExecOptions{Cwd: t.TempDir(), Timeout: 10 * time.Second})
			if err != nil {
				t.Fatal(err)
			}
			supplementErr := make(chan error, 1)
			for message := range session.Messages {
				if message.Type == MessageStatus {
					go func() {
						res, err := session.Supplement(context.Background(), "Human message:\nhold this", tc.mode)
						if err != nil {
							supplementErr <- err
							return
						}
						supplementErr <- <-res.Done
					}()
				}
			}
			if result := <-session.Result; result.Status != "completed" {
				t.Fatalf("fixture did not complete: %#v", result)
			}
			err = <-supplementErr
			if tc.wantTurnEnded {
				if !errors.Is(err, ErrSupplementTurnEnded) {
					t.Fatalf("Supplement error = %v, want ErrSupplementTurnEnded", err)
				}
				if !strings.Contains(err.Error(), "turn ended before the queued message was applied") {
					t.Fatalf("Supplement error = %v, want the turn-ended reason", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("Supplement error = %v, want delivered", err)
			}
		})
	}
}

// M-912 P0: the terminal result latches the turn end exactly once, so a queue
// waiter parked on accepted can fail instead of outliving the run.
func TestDshTurnEndedLatch(t *testing.T) {
	msgs := make(chan Message, 16)
	state := &dshRunState{requestID: "task-1", inboxStateCh: make(chan dshInboxState, 16)}

	select {
	case <-dshTurnEndedChan(state):
		t.Fatal("turn-ended channel closed before the result frame")
	default:
	}
	// The terminal result latches exactly once; a second result frame must
	// not panic on a double close.
	result := dshFrame{Version: DshProtocolVersion, Type: "result", RequestID: "task-1", Status: "completed"}
	handleDshFrame(result, "task-1", msgs, state)
	handleDshFrame(result, "task-1", msgs, state)
	if !dshTurnEnded(state) {
		t.Fatal("turn did not latch ended on the result frame")
	}
	select {
	case <-dshTurnEndedChan(state):
	default:
		t.Fatal("turn-ended channel is not closed after the result frame")
	}
}

// M-912 P0: a rejected/applied frame resolves the oldest deferred queue slot
// only. With several queues pending, resolving the newest locally would fail
// it with an older command's rejection.
func TestDshQueueFramesResolveOldestInFIFO(t *testing.T) {
	msgs := make(chan Message, 16)
	state := &dshRunState{requestID: "task-q", inboxStateCh: make(chan dshInboxState, 8)}
	first, second := make(chan error, 1), make(chan error, 1)
	state.queueDeferred = []chan error{first, second}

	handleDshFrame(dshFrame{
		Version: DshProtocolVersion, Type: "inbox_state", RequestID: "task-q",
		Command: "queue", State: "rejected", Reason: "run_finished",
	}, "task-q", msgs, state)
	select {
	case err := <-first:
		if !errors.Is(err, ErrSupplementTurnEnded) {
			t.Fatalf("oldest rejection error = %v, want ErrSupplementTurnEnded", err)
		}
	default:
		t.Fatal("oldest deferred queue was not resolved by the rejection")
	}
	select {
	case err := <-second:
		t.Fatalf("newer deferred queue resolved by an older rejection: %v", err)
	default:
	}

	handleDshFrame(dshFrame{
		Version: DshProtocolVersion, Type: "inbox_state", RequestID: "task-q",
		Command: "queue", State: "applied",
	}, "task-q", msgs, state)
	select {
	case err := <-second:
		if err != nil {
			t.Fatalf("newer applied error = %v, want delivered", err)
		}
	default:
		t.Fatal("newer deferred queue was not resolved by applied")
	}
	state.mu.Lock()
	remaining := len(state.queueDeferred)
	state.mu.Unlock()
	if remaining != 0 {
		t.Fatalf("deferred slots left = %d, want 0", remaining)
	}
}

// M-912 P0: the first-ack waiter must leave frame resolution to
// handleDshFrame. A rejected frame is also copied to the shared ack channel;
// consuming it locally used to fail the newest slot with the older rejection.
func TestDshQueueWaiterDoesNotResolveRejectionLocally(t *testing.T) {
	state := &dshRunState{requestID: "task-q", inboxStateCh: make(chan dshInboxState, 4), queueCapable: true}
	state.writeCommand = func(any) error { return nil }
	resCh := make(chan *SupplementResult, 1)
	go func() {
		res, err := dshSupplement(state, "Human message:\nhold this", "queue", context.Background())
		if err != nil {
			resCh <- nil
			return
		}
		resCh <- res
	}()
	deadline := time.Now().Add(time.Second)
	for {
		state.mu.Lock()
		registered := len(state.queueDeferred)
		state.mu.Unlock()
		if registered == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("deferred queue slot was not registered")
		}
		time.Sleep(time.Millisecond)
	}
	state.inboxStateCh <- dshInboxState{Command: "queue", State: "rejected", Reason: "run_finished"}
	var res *SupplementResult
	select {
	case res = <-resCh:
	case <-time.After(time.Second):
		t.Fatal("queue waiter did not return on the first ack")
	}
	if res == nil || res.Done == nil {
		t.Fatal("queue supplement returned no deferred result")
	}
	select {
	case err := <-res.Done:
		t.Fatalf("first-ack waiter resolved the rejection locally: %v", err)
	default:
	}
	handleDshFrame(dshFrame{
		Version: DshProtocolVersion, Type: "inbox_state", RequestID: "task-q",
		Command: "queue", State: "rejected", Reason: "run_finished",
	}, "task-q", make(chan Message, 4), state)
	select {
	case err := <-res.Done:
		if !errors.Is(err, ErrSupplementTurnEnded) {
			t.Fatalf("handleDshFrame rejection error = %v, want ErrSupplementTurnEnded", err)
		}
	case <-time.After(time.Second):
		t.Fatal("handleDshFrame did not resolve the deferred queue")
	}
}

// M-912 P0: a pre-registered slot must be unregistered when no command writer
// is available, so a later frame cannot resolve it on behalf of this failed
// supplement.
func TestDshQueueWriterUnavailableUnregistersDeferredSlot(t *testing.T) {
	state := &dshRunState{requestID: "task-q", inboxStateCh: make(chan dshInboxState, 4), queueCapable: true}
	res, err := dshSupplement(state, "Human message:\nhold this", "queue", context.Background())
	if err == nil || res != nil {
		t.Fatalf("dshSupplement without a writer = (%#v, %v), want (nil, error)", res, err)
	}
	state.mu.Lock()
	remaining := len(state.queueDeferred)
	state.mu.Unlock()
	if remaining != 0 {
		t.Fatalf("deferred slots left = %d, want 0", remaining)
	}
}
