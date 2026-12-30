package daemon

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/multica-ai/multica/server/pkg/agent"
)

type leaseTestBackend struct {
	finish     chan struct{}
	stopped    chan struct{} // closed when the daemon cancels the run
	notices    chan string   // nonce of every notice the daemon tried to send
	supplement func() (*agent.SupplementResult, error)
}

func newLeaseTestBackend() *leaseTestBackend {
	return &leaseTestBackend{
		finish:  make(chan struct{}),
		stopped: make(chan struct{}),
		notices: make(chan string, 64),
		// The shape every wrapSupplement adapter returns on success.
		supplement: func() (*agent.SupplementResult, error) { return nil, nil },
	}
}

var leaseNoncePattern = regexp.MustCompile(`--nonce (ext-[0-9a-f]+) --reason "<progress`)

func (b *leaseTestBackend) Execute(ctx context.Context, _ string, _ agent.ExecOptions) (*agent.Session, error) {
	messages := make(chan agent.Message)
	close(messages)
	results := make(chan agent.Result, 1)
	go func() {
		select {
		case <-b.finish:
			results <- agent.Result{Status: "completed", SessionID: "s1"}
		case <-ctx.Done():
			close(b.stopped)
			results <- agent.Result{Status: "aborted", SessionID: "s1"}
		}
	}()
	return &agent.Session{
		Messages:        messages,
		Result:          results,
		SupplementReady: func() bool { return true },
		Supplement: func(_ context.Context, text, _ string) (*agent.SupplementResult, error) {
			match := leaseNoncePattern.FindStringSubmatch(text)
			if match == nil {
				return nil, errors.New("notice has no runnable command: " + text)
			}
			select {
			case b.notices <- match[1]:
			default:
			}
			return b.supplement()
		},
	}, nil
}

func setLease(t *testing.T, slice, grace string) {
	t.Helper()
	t.Setenv("MULTICA_RUN_LEASE_SLICE", slice)
	t.Setenv("MULTICA_RUN_LEASE_GRACE", grace)
}

func startLeased(t *testing.T, d *Daemon, b *leaseTestBackend, negotiated bool) *agent.Session {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	session, err := d.leaseBackend(b, "task-1", new(atomic.Int32), slog.Default()).
		Execute(ctx, "work", agent.ExecOptions{EnableTaskSupplement: negotiated})
	if err != nil {
		t.Fatal(err)
	}
	return session
}

func extend(d *Daemon, token, nonce, reason string) int {
	req := httptest.NewRequest(http.MethodPost, "/task/extend",
		strings.NewReader(`{"nonce":"`+nonce+`","reason":"`+reason+`"}`))
	req.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()
	d.taskExtendHandler()(rec, req)
	return rec.Code
}

func leaseTestDaemon(t *testing.T) *Daemon {
	d := newTestDaemon(t)
	d.registerActiveRepoCheckoutTask("tok", activeRepoCheckoutTask{TaskID: "task-1"})
	return d
}

func nextNotice(t *testing.T, b *leaseTestBackend) string {
	t.Helper()
	select {
	case nonce := <-b.notices:
		return nonce
	case <-b.stopped:
		t.Fatal("run was stopped while waiting for a notice")
	case <-time.After(5 * time.Second):
		t.Fatal("no notice")
	}
	return ""
}

func finishAndRead(t *testing.T, b *leaseTestBackend, session *agent.Session) agent.Result {
	t.Helper()
	close(b.finish)
	return readResult(t, session)
}

func readResult(t *testing.T, session *agent.Session) agent.Result {
	t.Helper()
	select {
	case result := <-session.Result:
		return result
	case <-time.After(5 * time.Second):
		t.Fatal("no result")
	}
	return agent.Result{}
}

func TestRunLeaseRenewsRepeatedly(t *testing.T) {
	setLease(t, "50ms", "2s")
	d, b := leaseTestDaemon(t), newLeaseTestBackend()
	session := startLeased(t, d, b, true)

	previous := ""
	for i := range 3 {
		nonce := nextNotice(t, b)
		if i > 0 {
			if code := extend(d, "tok", previous, "stale"); code != http.StatusConflict {
				t.Fatalf("stale nonce: %d", code)
			}
		}
		if code := extend(d, "tok", nonce, "progress"); code != http.StatusOK {
			t.Fatalf("extension %d: %d", i+1, code)
		}
		previous = nonce
	}
	if got := finishAndRead(t, b, session).Status; got != "completed" {
		t.Fatalf("status = %q", got)
	}
}

func TestRunLeaseStopsUnansweredRun(t *testing.T) {
	setLease(t, "20ms", "50ms")
	d, b := leaseTestDaemon(t), newLeaseTestBackend()
	session := startLeased(t, d, b, true)

	nonce := nextNotice(t, b)
	if code := extend(d, "tok", "ext-wrong", "progress"); code != http.StatusConflict {
		t.Fatalf("wrong nonce: %d", code)
	}
	result := readResult(t, session)
	if result.Status != runLeaseExpiredStatus || result.SessionID != "s1" {
		t.Fatalf("result = %+v", result)
	}
	if code := extend(d, "tok", nonce, "late"); code != http.StatusConflict {
		t.Fatalf("extend after the run ended: %d", code)
	}
}

// An agent can run the command before the delivery is acknowledged.
func TestRunLeaseKeepsEarlyExtension(t *testing.T) {
	setLease(t, "500ms", "200ms")
	d, b := leaseTestDaemon(t), newLeaseTestBackend()
	done := make(chan error, 1)
	b.supplement = func() (*agent.SupplementResult, error) {
		return &agent.SupplementResult{Done: done}, nil
	}
	session := startLeased(t, d, b, true)

	nonce := nextNotice(t, b)
	if code := extend(d, "tok", nonce, "progress"); code != http.StatusOK {
		t.Fatalf("early extend: %d", code)
	}
	done <- nil
	time.Sleep(350 * time.Millisecond) // past the grace window, inside the slice
	if got := finishAndRead(t, b, session).Status; got != "completed" {
		t.Fatalf("status = %q", got)
	}
}

func TestRunLeaseNeverStopsAnUntoldRun(t *testing.T) {
	failedDone := func() (*agent.SupplementResult, error) {
		done := make(chan error, 1)
		done <- errors.New("rejected")
		return &agent.SupplementResult{Done: done}, nil
	}
	for name, supplement := range map[string]func() (*agent.SupplementResult, error){
		"call fails":     func() (*agent.SupplementResult, error) { return nil, errors.New("agy hooks unavailable") },
		"delivery fails": failedDone,
		"never delivers": func() (*agent.SupplementResult, error) {
			return &agent.SupplementResult{Done: make(chan error)}, nil
		},
	} {
		t.Run(name, func(t *testing.T) {
			setLease(t, "10ms", "20ms")
			d, b := leaseTestDaemon(t), newLeaseTestBackend()
			b.supplement = supplement
			session := startLeased(t, d, b, true)
			nextNotice(t, b)
			time.Sleep(200 * time.Millisecond)
			if got := finishAndRead(t, b, session).Status; got != "completed" {
				t.Fatalf("status = %q", got)
			}
		})
	}
}

func TestRunLeaseSkipsRunsWithoutSupplement(t *testing.T) {
	setLease(t, "10ms", "20ms")
	d, b := leaseTestDaemon(t), newLeaseTestBackend()
	session := startLeased(t, d, b, false)
	time.Sleep(100 * time.Millisecond)
	if len(b.notices) != 0 {
		t.Fatal("notice sent to a run that did not negotiate additional messages")
	}
	if got := finishAndRead(t, b, session).Status; got != "completed" {
		t.Fatalf("status = %q", got)
	}
}

func TestRunLeaseSparesARunWaitingOnAPerson(t *testing.T) {
	setLease(t, "10ms", "200ms")
	d, b := leaseTestDaemon(t), newLeaseTestBackend()
	session := startLeased(t, d, b, true)

	// Asked after the notice landed: the grace window must not end the run.
	nextNotice(t, b)
	d.runLeaseForTask("task-1").asked("call-1")
	time.Sleep(400 * time.Millisecond)
	select {
	case <-b.stopped:
		t.Fatal("run stopped while waiting on a person")
	default:
	}
	if len(b.notices) != 0 {
		t.Fatal("notice sent while a question is pending")
	}
	// Answered: the lease applies again, and an ignored notice stops the run.
	d.runLeaseForTask("task-1").toolReturned("call-1")
	if got := readResult(t, session).Status; got != runLeaseExpiredStatus {
		t.Fatalf("status = %q", got)
	}
}

// accept and expire share one lock: whichever is first wins.
func TestRunLeaseAcceptAndExpireAreExclusive(t *testing.T) {
	l := &runLease{}
	l.arm("ext-1")
	if status, _, _ := l.accept("ext-1", " "); status != http.StatusUnprocessableEntity {
		t.Fatalf("blank reason: %d", status)
	}
	if status, n, _ := l.accept("ext-1", "progress"); status != http.StatusOK || n != 1 {
		t.Fatalf("accept: %d %d", status, n)
	}
	if l.expire() {
		t.Fatal("expired after an accepted extension")
	}
	l.arm("ext-2")
	if !l.expire() {
		t.Fatal("unanswered notice did not expire")
	}
	if status, _, _ := l.accept("ext-2", "progress"); status != http.StatusGone {
		t.Fatalf("late accept: %d", status)
	}
}

func TestRunLeaseExtendNeedsTaskToken(t *testing.T) {
	d := leaseTestDaemon(t)
	if code := extend(d, "other", "ext-1", "progress"); code != http.StatusUnauthorized {
		t.Fatalf("code = %d", code)
	}
}

// End to end through the daemon's own execute path.
func TestExecuteAndDrainAppliesRunLease(t *testing.T) {
	setLease(t, "20ms", "50ms")
	d := taskSupplementTestDaemon(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	})
	result, _, err := d.executeAndDrain(t.Context(), newLeaseTestBackend(), "work",
		agent.ExecOptions{EnableTaskSupplement: true}, d.logger, "task-1", "", new(atomic.Int32), false)
	if err != nil {
		t.Fatal(err)
	}
	if result.Status != runLeaseExpiredStatus {
		t.Fatalf("status = %q", result.Status)
	}
	outcome := runLeaseExpiredResult(result, "w", "e", nil)
	if outcome.Status != "blocked" || outcome.FailureReason != "lease_expired_no_extension" {
		t.Fatalf("outcome = %+v", outcome)
	}
}

// (a) A tool running at delivery that returns after more than grace gets the full window.
func TestRunLeaseToolAtDeliveryGetsFullGraceWindow(t *testing.T) {
	setLease(t, "20ms", "200ms")
	d, b := leaseTestDaemon(t), newLeaseTestBackend()
	b.supplement = func() (*agent.SupplementResult, error) {
		d.runLeaseForTask("task-1").toolStarted()
		return nil, nil
	}
	session := startLeased(t, d, b, true)

	nonce := nextNotice(t, b)
	time.Sleep(300 * time.Millisecond) // longer than grace while the tool is running
	select {
	case <-b.stopped:
		t.Fatal("run stopped while tool was running at delivery")
	default:
	}
	d.runLeaseForTask("task-1").toolReturned("c1")
	time.Sleep(100 * time.Millisecond) // inside the full 200ms grace window
	if code := extend(d, "tok", nonce, "finished long tool"); code != http.StatusOK {
		t.Fatalf("extend within full window after tool return: %d", code)
	}
	if got := finishAndRead(t, b, session).Status; got != "completed" {
		t.Fatalf("status = %q", got)
	}
}

// (b) A tool that starts inside the window and returns after its original end keeps the unused time.
func TestRunLeaseToolInsideWindowKeepsUnusedTime(t *testing.T) {
	setLease(t, "20ms", "400ms")
	d, b := leaseTestDaemon(t), newLeaseTestBackend()
	session := startLeased(t, d, b, true)

	nextNotice(t, b)
	time.Sleep(200 * time.Millisecond) // consume half the grace window (~200ms unused)
	d.runLeaseForTask("task-1").toolStarted()
	time.Sleep(300 * time.Millisecond) // past the original 400ms window end
	select {
	case <-b.stopped:
		t.Fatal("run stopped while tool was running")
	default:
	}
	returnedAt := time.Now()
	d.runLeaseForTask("task-1").toolReturned("c1")
	time.Sleep(80 * time.Millisecond) // well inside the unused ~200ms
	select {
	case <-b.stopped:
		t.Fatal("run stopped immediately after tool returned instead of keeping unused grace time")
	default:
	}
	if got := readResult(t, session).Status; got != runLeaseExpiredStatus {
		t.Fatalf("status = %q", got)
	}
	if elapsed := time.Since(returnedAt); elapsed >= 350*time.Millisecond {
		t.Fatalf("grace window appears to have reset to full 400ms: expired %v after tool return", elapsed)
	}
}

// (c) Repeated short tools with no extend still expire.
func TestRunLeaseRepeatedShortToolsStillExpire(t *testing.T) {
	setLease(t, "20ms", "150ms")
	d, b := leaseTestDaemon(t), newLeaseTestBackend()
	session := startLeased(t, d, b, true)

	nextNotice(t, b)
	done := make(chan struct{})
	go func() {
		defer close(done)
		lease := d.runLeaseForTask("task-1")
		for {
			select {
			case <-b.stopped:
				return
			default:
			}
			lease.toolStarted()
			time.Sleep(15 * time.Millisecond)
			lease.toolReturned("c")
			time.Sleep(25 * time.Millisecond)
		}
	}()

	select {
	case result := <-session.Result:
		if result.Status != runLeaseExpiredStatus {
			t.Fatalf("status = %q", result.Status)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("repeated short tools prevented the lease from expiring")
	}
	<-done
}

func TestRunLeaseCannotExpireAfterTheResult(t *testing.T) {
	lease := &runLease{}
	lease.arm("ext-test")
	lease.finish()

	if lease.expire() || lease.isExpired() {
		t.Fatal("lease expired after the turn handed over its result")
	}
}

// A steered notice is read at the next step, so a long model generation does
// not use up the grace window.
func TestRunLeaseGraceStartsAtTheNextStep(t *testing.T) {
	setLease(t, "400ms", "50ms")
	d, b := leaseTestDaemon(t), newLeaseTestBackend()
	session := startLeased(t, d, b, true)

	nextNotice(t, b)
	time.Sleep(150 * time.Millisecond) // past the grace window, no step yet
	select {
	case <-b.stopped:
		t.Fatal("run stopped before it could read the notice")
	default:
	}
	steppedAt := time.Now()
	d.runLeaseForTask("task-1").toolStarted()
	d.runLeaseForTask("task-1").toolReturned("c1")
	if got := readResult(t, session).Status; got != runLeaseExpiredStatus {
		t.Fatalf("status = %q", got)
	}
	if elapsed := time.Since(steppedAt); elapsed >= 200*time.Millisecond {
		t.Fatalf("expired %v after the step, want about the 50ms grace", elapsed)
	}
}
