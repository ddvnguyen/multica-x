package daemon

import (
	"context"
	"errors"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/multica-ai/multica/server/pkg/agent"
	"github.com/multica-ai/multica/server/pkg/taskfailure"
)

var noticeNonceRE = regexp.MustCompile(`--nonce (\S+)`)

func extractNonceFromNotice(t *testing.T, notice string) string {
	t.Helper()
	m := noticeNonceRE.FindStringSubmatch(notice)
	if len(m) < 2 {
		t.Fatalf("notice missing --nonce: %q", notice)
	}
	return m[1]
}

func TestRunLease_AcceptExtensionEarly(t *testing.T) {
	l := newRunLease("task-1")
	nonce := "ext-early"
	round, renewed := l.beginNotice(nonce)
	if round == 0 || renewed == nil {
		t.Fatal("beginNotice failed")
	}
	ok, status, msg := l.acceptExtension(nonce, "progress")
	if !ok {
		t.Fatalf("early extend rejected: %d %s", status, msg)
	}
	if status != 200 {
		t.Fatalf("status = %d", status)
	}
	if l.extensionCount() != 1 {
		t.Fatalf("extensions = %d", l.extensionCount())
	}
	alreadyRenewed, active := l.startGrace(round, time.Second)
	if !active || !alreadyRenewed {
		t.Fatalf("startGrace = (%v, %v), want (true, true)", alreadyRenewed, active)
	}
	if l.expireIfUnanswered(round) {
		t.Fatal("expireIfUnanswered expired an already-renewed round")
	}
}

func TestRunLease_AcceptExtensionInvalidNonce(t *testing.T) {
	l := newRunLease("task-1")
	l.beginNotice("ext-early")
	ok, status, _ := l.acceptExtension("wrong", "progress")
	if ok {
		t.Fatal("invalid nonce accepted")
	}
	if status != 409 {
		t.Fatalf("status = %d", status)
	}
}

func TestRunLease_AcceptExtensionBlankReason(t *testing.T) {
	l := newRunLease("task-1")
	l.beginNotice("ext-early")
	ok, status, _ := l.acceptExtension("ext-early", "   ")
	if ok {
		t.Fatal("blank reason accepted")
	}
	if status != 422 {
		t.Fatalf("status = %d", status)
	}
}

func TestRunLease_AcceptExtensionNoNotice(t *testing.T) {
	l := newRunLease("task-1")
	ok, status, _ := l.acceptExtension("ext", "progress")
	if ok {
		t.Fatal("extend with no notice accepted")
	}
	if status != 409 {
		t.Fatalf("status = %d", status)
	}
}

func TestRunLease_ExpireIfUnansweredBlocksExtend(t *testing.T) {
	l := newRunLease("task-1")
	nonce := "ext-1"
	round, _ := l.beginNotice(nonce)
	alreadyRenewed, active := l.startGrace(round, time.Second)
	if alreadyRenewed || !active {
		t.Fatalf("startGrace = (%v, %v), want (false, true)", alreadyRenewed, active)
	}
	if !l.expireIfUnanswered(round) {
		t.Fatal("expireIfUnanswered should have expired unanswered grace round")
	}
	ok, status, _ := l.acceptExtension(nonce, "progress")
	if ok {
		t.Fatal("extend after expiry accepted")
	}
	if status != 410 {
		t.Fatalf("status = %d", status)
	}
}

// (a) Early extend before SupplementResult.Done resolves must NOT be discarded
// or cause cancellation, and notice text must not contain literal backslashes.
func TestRunLease_SupervisorEarlyExtendBeforeDone(t *testing.T) {
	d := &Daemon{}
	lease := newRunLease("task-early")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var calls atomic.Int32
	done := make(chan struct{})
	session := &agent.Session{
		SupplementReady: func() bool { return true },
		Supplement: func(_ context.Context, text, _ string) (*agent.SupplementResult, error) {
			if strings.Contains(text, `\"`) {
				t.Errorf("notice contains literal backslash-quote: %q", text)
			}
			n := calls.Add(1)
			resDone := make(chan error, 1)
			if n == 1 {
				nonce := extractNonceFromNotice(t, text)
				go func() {
					ok, status, msg := lease.acceptExtension(nonce, "still working on tests")
					if !ok || status != 200 {
						t.Errorf("early extend failed: ok=%v status=%d msg=%s", ok, status, msg)
					}
					// Resolve Done only after extend has already been accepted.
					time.Sleep(15 * time.Millisecond)
					resDone <- nil
				}()
			} else {
				resDone <- nil
				cancel()
			}
			return &agent.SupplementResult{Done: resDone}, nil
		},
	}

	go func() {
		defer close(done)
		d.runLeaseSupervisorWithDurations(ctx, cancel, session, lease.taskID, lease, 20*time.Millisecond, 60*time.Millisecond, discardLogger())
	}()

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("supervisor did not exit")
	}

	if lease.isExpired() {
		t.Fatal("lease expired despite early extension before res.Done")
	}
	if lease.extensionCount() != 1 {
		t.Fatalf("extensions = %d, want 1", lease.extensionCount())
	}
}

// (b) Concurrent extend racing with grace timer expiry must never leave the
// lease expired AND accepted at the same time.
func TestRunLease_SupervisorConcurrentExtendVsGraceTimer(t *testing.T) {
	for i := 0; i < 40; i++ {
		l := newRunLease("task-race")
		nonce := "ext-race"
		round, _ := l.beginNotice(nonce)
		l.startGrace(round, 50*time.Millisecond)

		var wg sync.WaitGroup
		var extOK atomic.Bool
		var expired atomic.Bool
		wg.Add(2)
		go func() {
			defer wg.Done()
			ok, _, _ := l.acceptExtension(nonce, "racing extend")
			extOK.Store(ok)
		}()
		go func() {
			defer wg.Done()
			expired.Store(l.expireIfUnanswered(round))
		}()
		wg.Wait()

		if extOK.Load() && expired.Load() {
			t.Fatalf("iter %d: both acceptExtension and expireIfUnanswered succeeded", i)
		}
		if !extOK.Load() && !expired.Load() {
			t.Fatalf("iter %d: neither acceptExtension nor expireIfUnanswered succeeded", i)
		}
		if extOK.Load() && l.isExpired() {
			t.Fatalf("iter %d: accepted extend left lease expired", i)
		}
		if expired.Load() && !l.isExpired() {
			t.Fatalf("iter %d: expireIfUnanswered returned true without setting expired", i)
		}
	}
}

// (c) 3+ consecutive renewals, plus wrong/stale nonce (409) and blank reason (422).
func TestRunLease_SupervisorMultipleRenewalsAndRejections(t *testing.T) {
	d := &Daemon{}
	lease := newRunLease("task-multi")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var calls atomic.Int32
	var staleNonce string
	done := make(chan struct{})
	session := &agent.Session{
		SupplementReady: func() bool { return true },
		Supplement: func(_ context.Context, text, _ string) (*agent.SupplementResult, error) {
			n := calls.Add(1)
			nonce := extractNonceFromNotice(t, text)
			resDone := make(chan error, 1)
			resDone <- nil
			go func() {
				// Wait briefly so grace has started for normal-path renewals.
				time.Sleep(10 * time.Millisecond)
				if n == 2 && staleNonce != "" {
					if ok, status, _ := lease.acceptExtension(staleNonce, "stale retry"); ok || status != 409 {
						t.Errorf("stale nonce got ok=%v status=%d, want (false, 409)", ok, status)
					}
					if ok, status, _ := lease.acceptExtension("wrong-nonce", "wrong"); ok || status != 409 {
						t.Errorf("wrong nonce got ok=%v status=%d, want (false, 409)", ok, status)
					}
					if ok, status, _ := lease.acceptExtension(nonce, "   "); ok || status != 422 {
						t.Errorf("blank reason got ok=%v status=%d, want (false, 422)", ok, status)
					}
				}
				staleNonce = nonce
				if n <= 3 {
					if ok, status, msg := lease.acceptExtension(nonce, "progress checkpoint"); !ok || status != 200 {
						t.Errorf("renewal %d failed: ok=%v status=%d msg=%s", n, ok, status, msg)
					}
				} else {
					cancel()
				}
			}()
			return &agent.SupplementResult{Done: resDone}, nil
		},
	}

	go func() {
		defer close(done)
		d.runLeaseSupervisorWithDurations(ctx, cancel, session, lease.taskID, lease, 15*time.Millisecond, 120*time.Millisecond, discardLogger())
	}()

	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("supervisor did not exit")
	}

	if lease.isExpired() {
		t.Fatal("lease expired despite 3 valid renewals")
	}
	if lease.extensionCount() != 3 {
		t.Fatalf("extensions = %d, want 3", lease.extensionCount())
	}
}

// (d) Unanswered grace expiry cancels the run and maps to lease_expired_no_extension.
func TestRunLease_SupervisorUnansweredExpiry(t *testing.T) {
	d := &Daemon{}
	lease := newRunLease("task-expire")
	d.registerRunLease("tok-expire", lease)
	defer d.clearRunLease("tok-expire")

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	done := make(chan struct{})
	session := &agent.Session{
		SupplementReady: func() bool { return true },
		Supplement: func(_ context.Context, _ string, _ string) (*agent.SupplementResult, error) {
			resDone := make(chan error, 1)
			resDone <- nil
			return &agent.SupplementResult{Done: resDone}, nil
		},
	}

	go func() {
		defer close(done)
		d.runLeaseSupervisorWithDurations(ctx, cancel, session, lease.taskID, lease, 15*time.Millisecond, 30*time.Millisecond, discardLogger())
	}()

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("supervisor did not exit on expiry")
	}

	if ctx.Err() == nil {
		t.Fatal("expected agent context to be cancelled on unanswered grace expiry")
	}
	if !lease.isExpired() {
		t.Fatal("expected lease to be marked expired")
	}
	var res agent.Result
	var err error = errors.New("cancelled")
	d.applyLeaseExpired(&res, &err, lease.taskID)
	if res.Status != "lease_expired" || err != nil {
		t.Fatalf("applyLeaseExpired = (%+v, %v), want status=lease_expired err=nil", res, err)
	}
	tr := leaseExpiredTaskResult(res, "/w", "/e", nil)
	if tr.FailureReason != taskfailure.ReasonLeaseExpiredNoExtension.String() {
		t.Fatalf("FailureReason = %q, want %q", tr.FailureReason, taskfailure.ReasonLeaseExpiredNoExtension.String())
	}
}

// (e) Repeated delivery failures (both immediate err and res.Done err) must
// never expire or cancel the run.
func TestRunLease_SupervisorDeliveryFailuresNeverCancel(t *testing.T) {
	d := &Daemon{}
	lease := newRunLease("task-delivery-fail")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var calls atomic.Int32
	done := make(chan struct{})
	session := &agent.Session{
		SupplementReady: func() bool { return true },
		Supplement: func(_ context.Context, _ string, _ string) (*agent.SupplementResult, error) {
			n := calls.Add(1)
			if n == 4 {
				// Stop test cleanly after proving repeated failures do not cancel.
				defer cancel()
			}
			switch n {
			case 1:
				return nil, errors.New("agy hooks unavailable")
			case 2:
				return nil, nil
			default:
				resDone := make(chan error, 1)
				resDone <- errors.New("delivery failed")
				return &agent.SupplementResult{Done: resDone}, nil
			}
		},
	}

	go func() {
		defer close(done)
		d.runLeaseSupervisorWithDurations(ctx, cancel, session, lease.taskID, lease, 10*time.Millisecond, 30*time.Millisecond, discardLogger())
	}()

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("supervisor did not exit")
	}

	if lease.isExpired() {
		t.Fatal("delivery failures must never mark lease expired")
	}
	if calls.Load() < 4 {
		t.Fatalf("calls = %d, want >= 4", calls.Load())
	}
}

// (f) EnableTaskSupplement=false skips launching the supervisor even when
// Supplement and SupplementReady are set (e.g. dsh unnegotiated / worktree repair).
func TestRunLease_StartSupervisorSkippedWhenSupplementDisabled(t *testing.T) {
	d := &Daemon{}
	lease := newRunLease("task-disabled")
	d.registerRunLease("tok-disabled", lease)
	defer d.clearRunLease("tok-disabled")

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	session := &agent.Session{
		SupplementReady: func() bool { return true },
		Supplement: func(_ context.Context, _ string, _ string) (*agent.SupplementResult, error) {
			t.Fatal("Supplement must not be called when EnableTaskSupplement=false")
			return nil, nil
		},
	}

	done := d.startRunLeaseSupervisor(ctx, ctx, cancel, agent.ExecOptions{EnableTaskSupplement: false}, session, lease.taskID, discardLogger())
	if done != nil {
		t.Fatal("expected nil done channel when EnableTaskSupplement=false")
	}
}
