package agent

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestDshSupplementSerializesConcurrentSteerAndNotice(t *testing.T) {
	msgs := make(chan Message, 32)
	var inFlight atomic.Int32
	var maxInFlight atomic.Int32
	firstEntered := make(chan struct{})
	releaseFirst := make(chan struct{})
	var firstOnce sync.Once

	state := &dshRunState{
		requestID:    "task-concurrent",
		steerCapable: true,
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
		case dshSteerCommand:
			commandType = c.Type
		default:
			inFlight.Add(-1)
			return fmt.Errorf("unexpected command type %T", cmd)
		}
		go func() {
			isFirst := false
			firstOnce.Do(func() {
				isFirst = true
				close(firstEntered)
				<-releaseFirst
			})
			if !isFirst {
				time.Sleep(5 * time.Millisecond)
			}
			inFlight.Add(-1)
			handleDshFrame(dshFrame{
				Version: DshProtocolVersion, Type: "inbox_state", RequestID: "task-concurrent",
				Command: commandType, State: "accepted",
			}, "task-concurrent", msgs, state)
		}()
		return nil
	}

	const total = 6
	errs := make(chan error, total)
	// Launch the first caller (run-lease notice) and wait until it holds the gate.
	go func() {
		res, err := dshSupplement(state, "lease expiring soon", SupplementModeNotice, context.Background())
		if err != nil {
			errs <- err
			return
		}
		errs <- <-res.Done
	}()
	select {
	case <-firstEntered:
	case <-time.After(time.Second):
		t.Fatal("first handshake did not start")
	}

	// Overlap human steer and additional notice calls while the first handshake is in flight.
	for i := 1; i < total; i++ {
		mode := "steer"
		if i%2 == 0 {
			mode = SupplementModeNotice
		}
		go func(idx int, m string) {
			res, err := dshSupplement(state, fmt.Sprintf("Human message:\nmsg-%d", idx), m, context.Background())
			if err != nil {
				errs <- err
				return
			}
			errs <- <-res.Done
		}(i, mode)
	}

	// Allow queued waiters to contend on the gate before releasing the first handshake.
	time.Sleep(20 * time.Millisecond)
	close(releaseFirst)

	for i := 0; i < total; i++ {
		select {
		case err := <-errs:
			if err != nil {
				t.Fatalf("concurrent supplement %d failed: %v", i, err)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("timed out waiting for concurrent supplement %d", i)
		}
	}
	if got := maxInFlight.Load(); got != 1 {
		t.Fatalf("max concurrent handshakes in flight = %d, want 1", got)
	}
	state.mu.Lock()
	leftoverWaiter := state.inboxWaiter
	state.mu.Unlock()
	if leftoverWaiter != nil {
		t.Fatalf("inboxWaiter leaked after handshakes completed: %#v", leftoverWaiter)
	}
}

func TestDshSupplementGateAbortsOnContextCancel(t *testing.T) {
	msgs := make(chan Message, 8)
	firstEntered := make(chan struct{})
	releaseFirst := make(chan struct{})
	var writes atomic.Int32

	state := &dshRunState{
		requestID:    "task-cancel",
		steerCapable: true,
	}
	state.writeCommand = func(any) error {
		writes.Add(1)
		close(firstEntered)
		go func() {
			<-releaseFirst
			handleDshFrame(dshFrame{
				Version: DshProtocolVersion, Type: "inbox_state", RequestID: "task-cancel",
				Command: "steer", State: "accepted",
			}, "task-cancel", msgs, state)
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

	waitCtx, cancel := context.WithCancel(context.Background())
	secondErr := make(chan error, 1)
	go func() {
		_, err := dshSupplement(state, "Human message:\nsteer while blocked", "steer", waitCtx)
		secondErr <- err
	}()
	time.Sleep(15 * time.Millisecond)
	cancel()

	select {
	case err := <-secondErr:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("canceled waiter error = %v, want context.Canceled", err)
		}
	case <-time.After(500 * time.Millisecond):
		t.Fatal("canceled waiter did not abort gate acquisition promptly")
	}
	if got := writes.Load(); got != 1 {
		t.Fatalf("writeCommand calls = %d, want 1 (canceled caller must not write)", got)
	}

	close(releaseFirst)
	select {
	case err := <-firstErr:
		if err != nil {
			t.Fatalf("first handshake failed after second canceled: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("first handshake did not complete")
	}
}

func TestDshSupplementParkedQuestionPreservedUnderConcurrency(t *testing.T) {
	msgs := make(chan Message, 8)
	firstEntered := make(chan struct{})
	releaseFirst := make(chan struct{})
	var answerCalled atomic.Bool

	state := &dshRunState{
		requestID:        "task-parked",
		steerCapable:     true,
		questionsCapable: true,
		writeAnswer: func(dshAnswerCommand) error {
			answerCalled.Store(true)
			return nil
		},
	}
	state.writeCommand = func(any) error {
		close(firstEntered)
		go func() {
			<-releaseFirst
			handleDshFrame(dshFrame{
				Version: DshProtocolVersion, Type: "inbox_state", RequestID: "task-parked",
				Command: "steer", State: "accepted",
			}, "task-parked", msgs, state)
		}()
		return nil
	}

	firstErr := make(chan error, 1)
	go func() {
		res, err := dshSupplement(state, "Human message:\nfirst steer", "steer", context.Background())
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

	// A question parks while the first handshake holds the gate; a concurrent
	// SupplementModeNotice waiting on the gate must still observe pendingCallID
	// once it enters the serialized section.
	state.mu.Lock()
	state.pendingCallID = "call-parked"
	state.mu.Unlock()

	noticeErr := make(chan error, 1)
	go func() {
		_, err := dshSupplement(state, "lease notice", SupplementModeNotice, context.Background())
		noticeErr <- err
	}()
	time.Sleep(15 * time.Millisecond)
	close(releaseFirst)

	if err := <-firstErr; err != nil {
		t.Fatalf("first steer error = %v, want nil", err)
	}
	select {
	case err := <-noticeErr:
		if err == nil || !strings.Contains(err.Error(), "waiting on a question") {
			t.Fatalf("notice error = %v, want parked-question error", err)
		}
	case <-time.After(time.Second):
		t.Fatal("notice did not return")
	}
	if answerCalled.Load() {
		t.Fatal("notice must not answer a parked question")
	}
	state.mu.Lock()
	stillParked := state.pendingCallID
	state.mu.Unlock()
	if stillParked != "call-parked" {
		t.Fatalf("pendingCallID = %q, want call-parked", stillParked)
	}
}
