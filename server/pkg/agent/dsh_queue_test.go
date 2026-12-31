package agent

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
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

func TestDshSupplementConcurrentQueueSteerAndNoticePreservesFIFO(t *testing.T) {
	msgs := make(chan Message, 32)
	var inFlight atomic.Int32
	var maxInFlight atomic.Int32

	state := &dshRunState{
		requestID:    "task-q-mix",
		steerCapable: true,
		queueCapable: true,
	}
	state.writeCommand = func(cmd any) error {
		cur := inFlight.Add(1)
		for {
			prev := maxInFlight.Load()
			if cur <= prev || maxInFlight.CompareAndSwap(prev, cur) {
				break
			}
		}
		var commandType string
		switch c := cmd.(type) {
		case dshQueueCommand:
			commandType = c.Type
		case dshSteerCommand:
			commandType = c.Type
		default:
			inFlight.Add(-1)
			return fmt.Errorf("unexpected command type %T", cmd)
		}
		go func() {
			time.Sleep(5 * time.Millisecond)
			inFlight.Add(-1)
			handleDshFrame(dshFrame{
				Version: DshProtocolVersion, Type: "inbox_state", RequestID: "task-q-mix",
				Command: commandType, State: "accepted",
			}, "task-q-mix", msgs, state)
		}()
		return nil
	}

	// Queue 1 is accepted first; its deferred Done must stay pending while the
	// handshake gate is released for subsequent steer, notice, and queue calls.
	q1Res, err := dshSupplement(state, "Human message:\nfirst queued", "queue", context.Background())
	if err != nil {
		t.Fatalf("queue 1 handshake error = %v", err)
	}
	select {
	case err := <-q1Res.Done:
		t.Fatalf("queue 1 resolved before applied/rejected: %v", err)
	default:
	}

	var wg sync.WaitGroup
	steerErr := make(chan error, 1)
	noticeErr := make(chan error, 1)
	q2ResCh := make(chan *SupplementResult, 1)
	q2Err := make(chan error, 1)

	wg.Add(3)
	go func() {
		defer wg.Done()
		res, err := dshSupplement(state, "lease notice", SupplementModeNotice, context.Background())
		if err != nil {
			noticeErr <- err
			return
		}
		noticeErr <- <-res.Done
	}()
	go func() {
		defer wg.Done()
		res, err := dshSupplement(state, "Human message:\nsteer now", "steer", context.Background())
		if err != nil {
			steerErr <- err
			return
		}
		steerErr <- <-res.Done
	}()
	go func() {
		defer wg.Done()
		res, err := dshSupplement(state, "Human message:\nsecond queued", "queue", context.Background())
		q2ResCh <- res
		q2Err <- err
	}()
	wg.Wait()

	if err := <-noticeErr; err != nil {
		t.Fatalf("concurrent notice failed while queue 1 pending: %v", err)
	}
	if err := <-steerErr; err != nil {
		t.Fatalf("concurrent steer failed while queue 1 pending: %v", err)
	}
	if err := <-q2Err; err != nil {
		t.Fatalf("queue 2 handshake failed: %v", err)
	}
	q2Res := <-q2ResCh
	if q2Res == nil || q2Res.Done == nil {
		t.Fatal("queue 2 returned no deferred result")
	}
	if got := maxInFlight.Load(); got != 1 {
		t.Fatalf("max concurrent handshakes in flight = %d, want 1", got)
	}

	// FIFO resolution: first frame resolves queue 1 only, second resolves queue 2.
	handleDshFrame(dshFrame{
		Version: DshProtocolVersion, Type: "inbox_state", RequestID: "task-q-mix",
		Command: "queue", State: "rejected", Reason: "run_finished",
	}, "task-q-mix", msgs, state)
	select {
	case err := <-q1Res.Done:
		if !errors.Is(err, ErrSupplementTurnEnded) {
			t.Fatalf("queue 1 resolution error = %v, want ErrSupplementTurnEnded", err)
		}
	case <-time.After(time.Second):
		t.Fatal("queue 1 did not resolve on first queue frame")
	}
	select {
	case err := <-q2Res.Done:
		t.Fatalf("queue 2 resolved early by queue 1's frame: %v", err)
	default:
	}

	handleDshFrame(dshFrame{
		Version: DshProtocolVersion, Type: "inbox_state", RequestID: "task-q-mix",
		Command: "queue", State: "applied",
	}, "task-q-mix", msgs, state)
	select {
	case err := <-q2Res.Done:
		if err != nil {
			t.Fatalf("queue 2 applied error = %v, want nil", err)
		}
	case <-time.After(time.Second):
		t.Fatal("queue 2 did not resolve on second queue frame")
	}

	state.mu.Lock()
	remaining := len(state.queueDeferred)
	waiter := state.inboxWaiter
	state.mu.Unlock()
	if remaining != 0 || waiter != nil {
		t.Fatalf("leftover state: queueDeferred=%d inboxWaiter=%#v", remaining, waiter)
	}
}

func TestDshQueueCancelRemovesOnlyOwnDeferredSlot(t *testing.T) {
	msgs := make(chan Message, 16)
	var callCount atomic.Int32
	q2Written := make(chan struct{})

	state := &dshRunState{
		requestID:    "task-q-cancel",
		queueCapable: true,
	}
	state.writeCommand = func(any) error {
		n := callCount.Add(1)
		if n == 2 {
			// Hold queue 2 without an ack so its context cancellation fires.
			close(q2Written)
			return nil
		}
		go func() {
			handleDshFrame(dshFrame{
				Version: DshProtocolVersion, Type: "inbox_state", RequestID: "task-q-cancel",
				Command: "queue", State: "accepted",
			}, "task-q-cancel", msgs, state)
		}()
		return nil
	}

	q1Res, err := dshSupplement(state, "Human message:\nfirst", "queue", context.Background())
	if err != nil {
		t.Fatalf("queue 1 handshake error = %v", err)
	}

	q2Ctx, cancelQ2 := context.WithCancel(context.Background())
	q2Err := make(chan error, 1)
	go func() {
		_, err := dshSupplement(state, "Human message:\nsecond canceled", "queue", q2Ctx)
		q2Err <- err
	}()
	select {
	case <-q2Written:
	case <-time.After(time.Second):
		t.Fatal("queue 2 did not write command")
	}
	cancelQ2()
	select {
	case err := <-q2Err:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("queue 2 error = %v, want context.Canceled", err)
		}
	case <-time.After(time.Second):
		t.Fatal("queue 2 did not return after cancel")
	}

	q3Res, err := dshSupplement(state, "Human message:\nthird", "queue", context.Background())
	if err != nil {
		t.Fatalf("queue 3 handshake error = %v", err)
	}

	// Only q1 and q3 should remain in queueDeferred, in FIFO order.
	handleDshFrame(dshFrame{
		Version: DshProtocolVersion, Type: "inbox_state", RequestID: "task-q-cancel",
		Command: "queue", State: "applied",
	}, "task-q-cancel", msgs, state)
	select {
	case err := <-q1Res.Done:
		if err != nil {
			t.Fatalf("queue 1 error = %v, want nil", err)
		}
	case <-time.After(time.Second):
		t.Fatal("queue 1 did not resolve first")
	}
	select {
	case err := <-q3Res.Done:
		t.Fatalf("queue 3 resolved on queue 1's applied frame: %v", err)
	default:
	}

	handleDshFrame(dshFrame{
		Version: DshProtocolVersion, Type: "inbox_state", RequestID: "task-q-cancel",
		Command: "queue", State: "applied",
	}, "task-q-cancel", msgs, state)
	select {
	case err := <-q3Res.Done:
		if err != nil {
			t.Fatalf("queue 3 error = %v, want nil", err)
		}
	case <-time.After(time.Second):
		t.Fatal("queue 3 did not resolve second")
	}
}

func TestDshQueueGateAbortsOnTurnEnded(t *testing.T) {
	msgs := make(chan Message, 8)
	firstEntered := make(chan struct{})
	releaseFirst := make(chan struct{})
	var writes atomic.Int32

	state := &dshRunState{
		requestID:    "task-q-ended",
		steerCapable: true,
		queueCapable: true,
	}
	state.writeCommand = func(any) error {
		writes.Add(1)
		close(firstEntered)
		go func() {
			<-releaseFirst
			handleDshFrame(dshFrame{
				Version: DshProtocolVersion, Type: "inbox_state", RequestID: "task-q-ended",
				Command: "steer", State: "accepted",
			}, "task-q-ended", msgs, state)
		}()
		return nil
	}

	firstErr := make(chan error, 1)
	go func() {
		res, err := dshSupplement(state, "lease notice", SupplementModeNotice, context.Background())
		if err != nil {
			firstErr <- err
			return
		}
		firstErr <- <-res.Done
	}()
	select {
	case <-firstEntered:
	case <-time.After(time.Second):
		t.Fatal("first handshake did not enter")
	}

	queueDone := make(chan error, 1)
	go func() {
		res, err := dshSupplement(state, "Human message:\nqueued while gate held", "queue", context.Background())
		if err != nil {
			queueDone <- err
			return
		}
		queueDone <- <-res.Done
	}()
	time.Sleep(15 * time.Millisecond)

	// Ending the turn must immediately unblock the queue caller waiting on the gate.
	markDshTurnEnded(state)
	select {
	case err := <-queueDone:
		if !errors.Is(err, ErrSupplementTurnEnded) {
			t.Fatalf("queue error on turn end = %v, want ErrSupplementTurnEnded", err)
		}
	case <-time.After(500 * time.Millisecond):
		t.Fatal("queue caller blocked on gate did not unblock on turn end")
	}
	if got := writes.Load(); got != 1 {
		t.Fatalf("writeCommand calls = %d, want 1", got)
	}
	state.mu.Lock()
	remaining := len(state.queueDeferred)
	state.mu.Unlock()
	if remaining != 0 {
		t.Fatalf("deferred slots left = %d, want 0", remaining)
	}

	close(releaseFirst)
	if err := <-firstErr; err != nil {
		t.Fatalf("first handshake error = %v, want nil", err)
	}
}

func TestDshSupplementConcurrentLiveFixture(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell fixture")
	}
	bin := writeDshFixture(t, `
printf '%s\n' '{"v":1,"type":"ready","runtime":"dsh","plugin_version":"test","capabilities":{"steer":true,"queue":true}}'
IFS= read -r execute
printf '%s\n' '{"v":1,"type":"session","request_id":"task-live-race","session_id":"session-live-race","resumed":false}'
queued=0
for i in 1 2 3; do
  IFS= read -r cmd
  if printf '%s\n' "$cmd" | grep -q '"type":"queue"'; then
    queued=$((queued + 1))
    printf '%s\n' '{"v":1,"type":"inbox_state","request_id":"task-live-race","command":"queue","state":"accepted"}'
  elif printf '%s\n' "$cmd" | grep -q '"type":"steer"'; then
    printf '%s\n' '{"v":1,"type":"inbox_state","request_id":"task-live-race","command":"steer","state":"accepted"}'
  else
    exit 9
  fi
done
while [ "$queued" -gt 0 ]; do
  printf '%s\n' '{"v":1,"type":"inbox_state","request_id":"task-live-race","command":"queue","state":"applied"}'
  queued=$((queued - 1))
done
printf '%s\n' '{"v":1,"type":"result","request_id":"task-live-race","status":"completed","session_id":"session-live-race","output":"done","resume_rejected":false}'
`)
	b, err := New("dsh", Config{ExecutablePath: bin, TaskID: "task-live-race", Logger: slog.Default()})
	if err != nil {
		t.Fatal(err)
	}
	session, err := b.Execute(context.Background(), "hello", ExecOptions{Cwd: t.TempDir(), Timeout: 10 * time.Second})
	if err != nil {
		t.Fatal(err)
	}

	errs := make(chan error, 3)
	var launched sync.Once
	for message := range session.Messages {
		if message.Type == MessageStatus {
			launched.Do(func() {
				for _, tc := range []struct {
					text string
					mode string
				}{
					{text: "Human message:\nqueued follow-up", mode: "queue"},
					{text: "Human message:\nsteer now", mode: "steer"},
					{text: "run lease extension notice", mode: SupplementModeNotice},
				} {
					go func(text, mode string) {
						res, err := session.Supplement(context.Background(), text, mode)
						if err != nil {
							errs <- fmt.Errorf("%s: %w", mode, err)
							return
						}
						if res != nil && res.Done != nil {
							if derr := <-res.Done; derr != nil {
								errs <- fmt.Errorf("%s done: %w", mode, derr)
								return
							}
						}
						errs <- nil
					}(tc.text, tc.mode)
				}
			})
		}
	}
	if result := <-session.Result; result.Status != "completed" {
		t.Fatalf("fixture did not complete: %#v", result)
	}
	for i := 0; i < 3; i++ {
		if err := <-errs; err != nil {
			t.Fatalf("concurrent live supplement %d failed: %v", i, err)
		}
	}
}
