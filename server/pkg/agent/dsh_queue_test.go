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
						supplementErr <- session.Supplement(context.Background(), "Human message:\nhold this", tc.mode)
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

// M-912 P0: delivery accounting lives in the frame handler so an `applied`
// that arrives with no waiter parked still clears its `accepted`. Steer
// frames never touch the queue count, and the count floors at zero.
func TestDshQueuePendingAccounting(t *testing.T) {
	newFrame := func(command, state string) dshFrame {
		return dshFrame{
			Version: DshProtocolVersion, Type: "inbox_state",
			RequestID: "task-1", Command: command, State: state,
		}
	}
	msgs := make(chan Message, 16)
	state := &dshRunState{requestID: "task-1", inboxStateCh: make(chan dshInboxState, 16)}

	handleDshFrame(newFrame("queue", "accepted"), "task-1", msgs, state)
	if state.pendingQueue != 1 {
		t.Fatalf("pendingQueue = %d after accepted, want 1", state.pendingQueue)
	}
	handleDshFrame(newFrame("queue", "applied"), "task-1", msgs, state)
	if state.pendingQueue != 0 {
		t.Fatalf("pendingQueue = %d after applied, want 0", state.pendingQueue)
	}
	// A duplicate or stray `applied` never drives the count negative.
	handleDshFrame(newFrame("queue", "applied"), "task-1", msgs, state)
	if state.pendingQueue != 0 {
		t.Fatalf("pendingQueue = %d after stray applied, want 0", state.pendingQueue)
	}
	// Steer frames are not queue deliveries.
	handleDshFrame(newFrame("steer", "accepted"), "task-1", msgs, state)
	if state.pendingQueue != 0 {
		t.Fatalf("pendingQueue = %d after steer accepted, want 0", state.pendingQueue)
	}
	// The terminal result latches exactly once; a second result frame must
	// not panic on a double close.
	handleDshFrame(dshFrame{Version: DshProtocolVersion, Type: "result", RequestID: "task-1", Status: "completed"}, "task-1", msgs, state)
	handleDshFrame(dshFrame{Version: DshProtocolVersion, Type: "result", RequestID: "task-1", Status: "completed"}, "task-1", msgs, state)
	if !dshTurnEnded(state) {
		t.Fatal("turn did not latch ended on the result frame")
	}
	select {
	case <-dshTurnEndedChan(state):
	default:
		t.Fatal("turn-ended channel is not closed after the result frame")
	}
}
